/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package backup implements the S3 transfer primitives used by the backup and
// restore Jobs (ADR-014). It uses aws-sdk-go-v2 (deliberately not minio-go) and
// works against AWS S3 and any S3-compatible store (Ceph RGW, versitygw).
package backup

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// S3Config addresses an S3 (or S3-compatible) bucket and says how to reach
// it. Credentials are NOT carried here: CredentialsSource says where the Job
// finds them (credentialsProvider), so secrets never appear in argv.
type S3Config struct {
	// Bucket is the target S3 bucket.
	Bucket string
	// Endpoint is the S3 endpoint URL. Empty means AWS S3.
	Endpoint string
	// Region is the S3 region. Some S3-compatible stores ignore it.
	Region string
	// InsecureTLS disables TLS verification against the endpoint (test-only).
	InsecureTLS bool
	// CredentialsSource is secret (or empty), aws or huawei-cce-pod-identity.
	CredentialsSource string
	// Addressing is path, virtual, or empty: path-style for a custom
	// endpoint, the SDK's virtual-hosted style for AWS S3 (usePathStyle).
	Addressing string
	// SSE is kms, or empty for no server-side encryption header;
	// SSEKMSKeyID is the key id sent with it, as given.
	SSE         string
	SSEKMSKeyID string
	// Log, when set, receives the principal the client obtained, once, as
	// it is built.
	Log io.Writer

	httpClient *http.Client // tests: capture the requests
}

// Addressing styles and server-side encryption modes (ADR-014 amendment
// 2026-12-14, decision 5).
const (
	AddressingPath    = "path"
	AddressingVirtual = "virtual"
	SSEKMS            = "kms"
)

// usePathStyle decides the addressing style. Unset keeps what the client did
// before the setting existed: path-style for a custom endpoint, as most
// S3-compatible stores need, and the SDK's virtual-hosted style for AWS S3.
func usePathStyle(addressing, endpoint string) bool {
	switch addressing {
	case AddressingPath:
		return true
	case AddressingVirtual:
		return false
	default:
		return endpoint != ""
	}
}

// newClient builds an S3 client from cfg: its credential source, endpoint,
// addressing and optional insecure TLS. With cfg.Log set it obtains the
// credentials at once and logs whose they are, so a Job with the wrong
// identity says so before it touches the store.
func newClient(ctx context.Context, cfg S3Config) (*s3.Client, error) {
	httpClient := cfg.httpClient
	if httpClient == nil && cfg.InsecureTLS {
		httpClient = &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // opt-in test-only flag
		}}
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	// A pod-identity request that hangs is a failed attempt, retried, not a
	// Job that never ends.
	provider, err := credentialsProvider(cfg.CredentialsSource, os.Getenv, &http.Client{Timeout: podIdentityTimeout})
	if err != nil {
		return nil, err
	}
	var loadOpts []func(*awsconfig.LoadOptions) error
	if cfg.Region != "" {
		loadOpts = append(loadOpts, awsconfig.WithRegion(cfg.Region))
	}
	if provider != nil {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(provider))
	}
	if cfg.httpClient != nil || cfg.InsecureTLS {
		loadOpts = append(loadOpts, awsconfig.WithHTTPClient(httpClient))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load AWS config: %w", err)
	}
	if cfg.Log != nil {
		if err := logPrincipal(ctx, cfg, awsCfg); err != nil {
			return nil, err
		}
	}
	return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = usePathStyle(cfg.Addressing, cfg.Endpoint)
		// Checksums only where an operation requires them, as the SDK did
		// before 2025: its default CRC32 on every upload (a header, or an
		// aws-chunked body with a trailer) is refused by some S3-compatible
		// stores. Integrity is the manifest's sha256 per part, verified end
		// to end before any restore.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	}), nil
}

// stsTimeout bounds the caller-identity question: it is a log line, not a
// step, and STS may be unreachable or unpermitted from the Job.
const stsTimeout = 5 * time.Second

// podIdentityTimeout bounds one request to the pod-identity endpoint.
const podIdentityTimeout = 10 * time.Second

// logPrincipal obtains the credentials (the client then reuses them from the
// cache) and logs the principal; for the aws source it also asks STS whose
// they are, and reports a failure of that instead of failing.
func logPrincipal(ctx context.Context, cfg S3Config, awsCfg aws.Config) error {
	source := cfg.CredentialsSource
	if source == "" {
		source = CredentialsSecret
	}
	creds, err := awsCfg.Credentials.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("obtain credentials (source %s): %w", source, err)
	}
	_, _ = fmt.Fprintln(cfg.Log, principalLine(source, creds))
	if source != CredentialsAWS {
		return nil
	}
	stsCtx, cancel := context.WithTimeout(ctx, stsTimeout)
	defer cancel()
	out, err := sts.NewFromConfig(awsCfg, func(o *sts.Options) {
		o.RetryMaxAttempts = 1
	}).GetCallerIdentity(stsCtx, &sts.GetCallerIdentityInput{})
	if err != nil {
		_, _ = fmt.Fprintf(cfg.Log, "caller identity: not available (%v)\n", err)
		return nil
	}
	_, _ = fmt.Fprintf(cfg.Log, "caller identity: %s\n", aws.ToString(out.Arn))
	return nil
}

// store is the bucket as the set operations see it: whole objects, one request
// each. Nothing here uses multipart upload, so a bucket policy without the
// multipart permissions suffices and every object is at most one request.
type store struct {
	client *s3.Client
	bucket string
	// sse and sseKMSKeyID go on every PutObject; reads need no header.
	sse, sseKMSKeyID string
}

func newStore(ctx context.Context, cfg S3Config) (*store, error) {
	client, err := newClient(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &store{client: client, bucket: cfg.Bucket, sse: cfg.SSE, sseKMSKeyID: cfg.SSEKMSKeyID}, nil
}

// GetObject implements ObjectGetter; a missing key is ErrNotFound.
func (s *store) GetObject(ctx context.Context, key string) (io.ReadCloser, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		var nsk *s3types.NoSuchKey
		var nf *s3types.NotFound
		if errors.As(err, &nsk) || errors.As(err, &nf) {
			return nil, fmt.Errorf("s3://%s/%s: %w", s.bucket, key, ErrNotFound)
		}
		return nil, fmt.Errorf("get s3://%s/%s: %w", s.bucket, key, err)
	}
	return out.Body, nil
}

// putFile uploads a local file as one object with one PutObject.
func (s *store) putFile(ctx context.Context, key, localPath string) (int64, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", localPath, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", localPath, err)
	}
	in := &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          f,
		ContentLength: aws.Int64(fi.Size()),
	}
	if s.sse == SSEKMS {
		in.ServerSideEncryption = s3types.ServerSideEncryptionAwsKms
		if s.sseKMSKeyID != "" {
			in.SSEKMSKeyId = aws.String(s.sseKMSKeyID)
		}
	}
	if _, err := s.client.PutObject(ctx, in); err != nil {
		return 0, fmt.Errorf("put s3://%s/%s: %w", s.bucket, key, err)
	}
	return fi.Size(), nil
}

// UploadSet uploads the set staged in dir (the parts and the manifest.json
// the cutter wrote) under setPrefix: every part, one request each, in manifest
// order, then the manifest, last, which marks the set complete. Returns what
// was uploaded.
func UploadSet(ctx context.Context, cfg S3Config, setPrefix, dir string, log io.Writer) (UploadResult, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return UploadResult{}, fmt.Errorf("read staged manifest: %w", err)
	}
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return UploadResult{}, fmt.Errorf("staged manifest does not parse: %w", err)
	}
	if err := m.Validate(); err != nil {
		return UploadResult{}, fmt.Errorf("staged manifest: %w", err)
	}
	st, err := newStore(ctx, cfg)
	if err != nil {
		return UploadResult{}, err
	}
	setPrefix = strings.TrimSuffix(setPrefix, "/") + "/"
	for _, p := range m.Parts {
		n, err := st.putFile(ctx, setPrefix+p.Name, filepath.Join(dir, p.Name))
		if err != nil {
			return UploadResult{}, err
		}
		if n != p.Size {
			return UploadResult{}, fmt.Errorf("staged part %s is %d bytes, the manifest records %d", p.Name, n, p.Size)
		}
		_, _ = fmt.Fprintf(log, "uploaded %s (%d bytes)\n", setPrefix+p.Name, n)
	}
	manifestKey := setPrefix + ManifestName
	if _, err := st.putFile(ctx, manifestKey, filepath.Join(dir, ManifestName)); err != nil {
		return UploadResult{}, err
	}
	_, _ = fmt.Fprintf(log, "uploaded %s: %d part(s), %d entries, %d LDIF bytes\n",
		manifestKey, len(m.Parts), m.EntryCount, m.LDIFBytes)
	return NewUploadResult(manifestKey, m), nil
}

// openSource opens a restore source for reading the gzipped LDIF: a set's
// parts concatenated and verified as they are read, or a single object read
// as it is. verified says which. A part key is refused: it holds a fragment.
func openSource(ctx context.Context, st *store, key string) (r io.Reader, closeFn func(), verified bool, err error) {
	switch ClassifyKey(key) {
	case KeyPart:
		return nil, nil, false, fmt.Errorf("%s is one part of a backup set; restore from the set's %s", key, ManifestName)
	case KeySet:
		m, err := ReadManifest(ctx, st, key)
		if err != nil {
			return nil, nil, false, err
		}
		return NewSetReader(ctx, st, key, m), func() {}, true, nil
	default:
		body, err := st.GetObject(ctx, key)
		if err != nil {
			return nil, nil, false, err
		}
		return body, func() { _ = body.Close() }, false, nil
	}
}

// Download writes the restore source named by key to outPath as one gzip file
// (the concatenation of a set's parts, each checked against the manifest as it
// arrives). Returns whether the source was verified: a single-object backup
// from before sets has nothing to verify against.
func Download(ctx context.Context, cfg S3Config, key, outPath string) (bool, error) {
	st, err := newStore(ctx, cfg)
	if err != nil {
		return false, err
	}
	src, closeSrc, verified, err := openSource(ctx, st, key)
	if err != nil {
		return false, err
	}
	defer closeSrc()
	out, err := os.Create(outPath)
	if err != nil {
		return false, fmt.Errorf("create %s: %w", outPath, err)
	}
	// Close explicitly (not deferred) so the flush error is surfaced.
	_, copyErr := io.Copy(out, src)
	closeErr := out.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, fmt.Errorf("close %s: %w", outPath, closeErr)
	}
	return verified, nil
}

// Preflight validates that a backup is restorable BEFORE any destructive
// restore step, so a bad, unreachable, incomplete or wrong backup fails with
// neither downtime nor data loss (ADR-014): for a set, the manifest exists and
// names this suffix, and every part is downloaded and checked against its size
// and sha256; for both layouts the LDIF decompresses and its first entry is a
// restorable suffix entry (`dn: <suffix>`). Returns whether the source was
// verified, and the manifest's entry count (0 for a single object, which
// records none): a single-object backup is restored unverified.
//
// It runs in the restore preflight Job (ADR-014 amendment 2026-12-14, decision
// 3), never in the operator pod.
//
// The replication password is deliberately not checked. It once was, against a
// hash of cn=replication,<suffix> stamped onto the object, because a restored
// pod replicated as an identity that lived in the restored data. Since ADR-027
// a pod replicates as its node-local identity, converged from the database's
// Secret on every pod after the restore, so nothing in the dump decides it.
func Preflight(ctx context.Context, cfg S3Config, key, suffix string) (verified bool, entries int64, err error) {
	st, err := newStore(ctx, cfg)
	if err != nil {
		return false, 0, err
	}
	if ClassifyKey(key) == KeySet {
		m, err := ReadManifest(ctx, st, key)
		if err != nil {
			return false, 0, err
		}
		entries = m.EntryCount
		if !strings.EqualFold(m.Suffix, suffix) {
			return false, 0, fmt.Errorf("backup set %s is of suffix %q, the database's suffix is %q",
				SetPrefix(key), m.Suffix, suffix)
		}
		// Every byte of every part, before anything is scaled down.
		if _, err := io.Copy(io.Discard, NewSetReader(ctx, st, key, m)); err != nil {
			return false, 0, err
		}
	}
	// The suffix entry, from the start of the stream (a set's start was just
	// verified; reading it again costs the first part at most).
	src, closeSrc, verified, err := openSource(ctx, st, key)
	if err != nil {
		return false, 0, err
	}
	defer closeSrc()
	gz, err := gzip.NewReader(src)
	if err != nil {
		return false, 0, fmt.Errorf("backup s3://%s/%s is not valid gzip: %w", cfg.Bucket, key, err)
	}
	defer func() { _ = gz.Close() }()
	if err := validateSuffixEntry(gz, suffix); err != nil {
		return false, 0, fmt.Errorf("backup s3://%s/%s: %w", cfg.Bucket, key, err)
	}
	return verified, entries, nil
}

// DeleteBackup removes an expired backup, in retention's prune Job: a set
// whole, manifest first (DeleteSet); a single object from before sets as it
// is.
func DeleteBackup(ctx context.Context, cfg S3Config, key string) error {
	if ClassifyKey(key) == KeySet {
		return DeleteSet(ctx, cfg, key)
	}
	return Delete(ctx, cfg, key)
}

// Delete removes s3://<bucket>/<key>: retention pruning of a single-object
// backup.
func Delete(ctx context.Context, cfg S3Config, key string) error {
	st, err := newStore(ctx, cfg)
	if err != nil {
		return err
	}
	return st.delete(ctx, key)
}

func (s *store) delete(ctx context.Context, key string) error {
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}); err != nil {
		return fmt.Errorf("delete s3://%s/%s: %w", s.bucket, key, err)
	}
	return nil
}

// DeleteSet removes every object of the set named by manifestKey, the
// manifest first (ADR-014 decision 6), so a set interrupted halfway through
// its deletion can never pass verification as complete. The set's objects are
// found by listing its prefix, so a retry after a partial deletion finds the
// parts the manifest no longer names.
func DeleteSet(ctx context.Context, cfg S3Config, manifestKey string) error {
	st, err := newStore(ctx, cfg)
	if err != nil {
		return err
	}
	prefix := SetPrefix(manifestKey)
	// <cluster>/<database>/<timestamp>/ at the least: never list, and so never
	// delete, a shorter prefix than a set's own.
	if ClassifyKey(manifestKey) != KeySet || strings.Count(prefix, "/") < 3 {
		return fmt.Errorf("%q is not the manifest of a backup set; refusing to delete under %q", manifestKey, prefix)
	}
	var listed []string
	pager := s3.NewListObjectsV2Paginator(st.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(st.bucket),
		Prefix: aws.String(prefix),
	})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list s3://%s/%s: %w", st.bucket, prefix, err)
		}
		for _, o := range page.Contents {
			listed = append(listed, aws.ToString(o.Key))
		}
	}
	for _, key := range SetDeletionOrder(manifestKey, listed) {
		if err := st.delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

// validateSuffixEntry reads a decompressed slapcat LDIF stream and verifies the
// suffix entry is present AND restorable. slapcat emits the suffix entry first,
// so a short read suffices.
//
// Presence alone is not enough (ADR-025): a multi-site seed race can leave a pod
// with a GLUE suffix entry — objectClass top+glue, structuralObjectClass glue,
// no RDN attribute — which slapcat dumps faithfully (its DN line looks right)
// and slapadd then rejects with "(65) attribute '<rdn>' not allowed", AFTER the
// restore machine has already scaled the cluster to 0. Rejecting it here keeps
// the destroy-last guarantee: a corrupt artifact fails with neither downtime nor
// data loss. Three independent signals, any one of which rejects:
//
//   - objectClass contains "glue"
//   - structuralObjectClass is "glue"
//   - the suffix's RDN attribute (e.g. "dc" for "dc=example,dc=org") is absent
//     from the entry body — glue permits no attributes, and slapadd requires the
//     RDN attribute regardless of class
func validateSuffixEntry(r io.Reader, suffix string) error {
	want := "dn: " + suffix
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	const maxLines = 1000 // the suffix entry is slapcat's first entry

	// Phase 1: find the suffix entry's DN line.
	found := false
	lines := 0
	for ; sc.Scan() && lines < maxLines; lines++ {
		if strings.EqualFold(strings.TrimSpace(sc.Text()), want) {
			found = true
			break
		}
	}
	if !found {
		if err := sc.Err(); err != nil {
			return fmt.Errorf("read backup stream: %w", err)
		}
		return fmt.Errorf("does not contain suffix entry %q (wrong or corrupt backup)", suffix)
	}

	// Phase 2: read the suffix entry's body (up to the blank line that ends the
	// entry), unfolding LDIF continuation lines (leading space), and judge it.
	var logical []string
	for sc.Scan() && lines < maxLines {
		lines++
		raw := sc.Text()
		if strings.TrimSpace(raw) == "" {
			break // end of entry
		}
		if strings.HasPrefix(raw, " ") && len(logical) > 0 {
			logical[len(logical)-1] += raw[1:]
			continue
		}
		logical = append(logical, raw)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read backup stream: %w", err)
	}

	rdnAttr := suffixRDNAttr(suffix)
	rdnPresent := false
	for _, line := range logical {
		if v, ok := ldifValue(line, "objectClass"); ok && strings.EqualFold(strings.TrimSpace(v), "glue") {
			return fmt.Errorf("suffix entry %q is a glue entry (objectClass: glue) — "+
				"the backup source pod held a hidden glue suffix (multi-site seed race, ADR-025); "+
				"slapadd would reject this artifact. Take the backup from a pod whose suffix entry is real", suffix)
		}
		if v, ok := ldifValue(line, "structuralObjectClass"); ok && strings.EqualFold(strings.TrimSpace(v), "glue") {
			return fmt.Errorf("suffix entry %q has structuralObjectClass glue — "+
				"the backup source pod held a hidden glue suffix (multi-site seed race, ADR-025); "+
				"slapadd would reject this artifact. Take the backup from a pod whose suffix entry is real", suffix)
		}
		if rdnAttr != "" {
			if _, ok := ldifValue(line, rdnAttr); ok {
				rdnPresent = true
			}
		}
	}
	if rdnAttr != "" && !rdnPresent {
		return fmt.Errorf("suffix entry %q lacks its RDN attribute %q — "+
			"slapadd rejects an entry whose RDN attribute is absent (\"attribute '%s' not allowed\" "+
			"for a glue entry, ADR-025); the artifact is not restorable", suffix, rdnAttr, rdnAttr)
	}
	return nil
}

// suffixRDNAttr returns the attribute type of a suffix's first RDN — "dc" for
// "dc=example,dc=org", "o" for "o=example". Empty when the suffix does not
// parse (no "="), in which case the RDN-presence check is skipped rather than
// guessed: absence of evidence must not fail a valid artifact.
func suffixRDNAttr(suffix string) string {
	rdn := suffix
	if i := strings.IndexByte(rdn, ','); i >= 0 {
		rdn = rdn[:i]
	}
	// A multi-valued RDN (a+b=…) is exotic for a suffix; check the first type.
	if i := strings.IndexByte(rdn, '+'); i >= 0 {
		rdn = rdn[:i]
	}
	eq := strings.IndexByte(rdn, '=')
	if eq <= 0 {
		return ""
	}
	return strings.TrimSpace(rdn[:eq])
}

// ldifValue extracts attr's value from an LDIF line, handling base64 (`attr:: …`)
// and plain (`attr: …`) forms.
func ldifValue(line, attr string) (string, bool) {
	switch {
	case strings.HasPrefix(line, attr+":: "):
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len(attr)+3:]))
		if err != nil {
			return "", false
		}
		return string(dec), true
	case strings.HasPrefix(line, attr+": "):
		return strings.TrimSpace(line[len(attr)+2:]), true
	default:
		return "", false
	}
}
