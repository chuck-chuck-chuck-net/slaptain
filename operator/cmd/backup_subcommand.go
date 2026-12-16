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

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

// s3Subcommands are the multi-call entrypoints the backup/restore Jobs invoke on
// the operator binary (ADR-014). They run one step and exit, rather than
// starting the controller manager.
var s3Subcommands = map[string]bool{
	"copy-binary":       true,
	"backup-cut":        true,
	"backup-upload":     true,
	"restore-download":  true,
	"restore-preflight": true,
	"backup-delete":     true,
}

// maybeRunS3Subcommand dispatches to a one-shot step when invoked as
// `manager <subcommand> ...`, then exits. It returns false (and does nothing)
// for the normal manager invocation so main() proceeds to start the manager.
func maybeRunS3Subcommand() bool {
	if len(os.Args) < 2 || !s3Subcommands[os.Args[1]] {
		return false
	}
	name := os.Args[1]

	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var (
		bucket   = fs.String("bucket", "", "S3 bucket")
		endpoint = fs.String("endpoint", "", "S3 endpoint URL (empty for AWS S3)")
		region   = fs.String("region", "", "S3 region")
		key      = fs.String("key", "",
			"a backup's key: a set's manifest.json or a single object (restore-download, restore-preflight, backup-delete)")
		termLog = fs.String("termination-log", "/dev/termination-log",
			"where the result is written for the operator (backup-upload, restore-preflight)")
		out       = fs.String("out", "", "local path to write (restore-download)")
		setPrefix = fs.String("set-prefix", "", "key prefix of the backup set (backup-upload)")
		dir       = fs.String("dir", "", "staging directory holding the parts and manifest.json (backup-cut, backup-upload)")
		to        = fs.String("to", "", "path to copy this binary to (copy-binary)")
		insecure  = fs.Bool("insecure-tls", false, "skip TLS verification against the endpoint (test-only)")
		credSrc   = fs.String("credentials-source", backup.CredentialsSecret,
			"where the credentials come from: secret (AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY), "+
				"aws (the SDK's default chain), huawei-cce-pod-identity")
		addressing = fs.String("addressing", "",
			"path or virtual; unset: path-style for a custom endpoint, virtual-hosted for AWS S3")
		sse       = fs.String("sse", "", "server-side encryption sent with every upload: kms, or unset for none")
		sseKeyID  = fs.String("sse-kms-key-id", "", "the KMS key id sent with --sse kms, as given")
		partSize  = fs.Int64("part-size", backup.DefaultPartSize, "largest part in bytes (backup-cut)")
		m         backup.Manifest
		databases string
		floorCSN  string
	)
	fs.StringVar(&m.Cluster, "cluster", "", "cluster name, for the manifest (backup-cut)")
	fs.StringVar(&m.Database, "database", "", "database name, for the manifest (backup-cut)")
	fs.StringVar(&m.Suffix, "suffix", "",
		"database suffix: for the manifest (backup-cut), the target's (restore-preflight)")
	fs.StringVar(&m.SourcePod, "source-pod", "", "pod the dump is read from, for the manifest (backup-cut)")
	fs.StringVar(&m.Timestamp, "timestamp", "", "the backup's timestamp, for the manifest (backup-cut)")
	fs.StringVar(&databases, "databases", "", "comma-separated databases of the cluster, for the manifest (backup-cut)")
	fs.StringVar(&floorCSN, "floor-csn", "",
		"comma-separated contextCSN read from the source before the dump: a floor under the manifest's position (backup-cut)")
	// flag.ExitOnError handles parse errors for us.
	_ = fs.Parse(os.Args[2:])

	// Every step that builds a client logs the principal it obtained.
	cfg := backup.S3Config{Bucket: *bucket, Endpoint: *endpoint, Region: *region, InsecureTLS: *insecure,
		CredentialsSource: *credSrc, Addressing: *addressing, SSE: *sse, SSEKMSKeyID: *sseKeyID, Log: os.Stdout}
	ctx := context.Background()

	var err error
	switch name {
	case "copy-binary":
		err = copyBinary(*to)
	case "backup-cut":
		if databases != "" {
			m.Databases = strings.Split(databases, ",")
		}
		var floor []string
		if floorCSN != "" {
			floor = strings.Split(floorCSN, ",")
		}
		err = cutDump(os.Stdin, *dir, *partSize, floor, m)
	case "backup-upload":
		if *bucket == "" || *setPrefix == "" || *dir == "" {
			err = fmt.Errorf("--bucket, --set-prefix and --dir are required")
			break
		}
		var res backup.UploadResult
		if res, err = backup.UploadSet(ctx, cfg, *setPrefix, *dir, os.Stdout); err == nil {
			// The operator reads the backup's size from here, never from the
			// store. The upload itself succeeded, so a report that cannot be
			// written costs only the size in status.
			if werr := os.WriteFile(*termLog, []byte(res.Encode()), 0o644); werr != nil {
				fmt.Fprintf(os.Stderr, "warning: write the upload report to %s: %v\n", *termLog, werr)
			}
		}
	case "backup-delete":
		if *bucket == "" || *key == "" {
			err = fmt.Errorf("--bucket and --key are required")
			break
		}
		if err = backup.DeleteBackup(ctx, cfg, *key); err == nil {
			fmt.Printf("deleted the backup s3://%s/%s\n", *bucket, *key)
		}
	case "restore-download":
		if *bucket == "" || *key == "" || *out == "" {
			err = fmt.Errorf("--bucket, --key and --out are required")
			break
		}
		var verified bool
		if verified, err = backup.Download(ctx, cfg, *key, *out); err == nil {
			if verified {
				fmt.Printf("downloaded and verified the backup set s3://%s/%s to %s\n", *bucket, *key, *out)
			} else {
				fmt.Printf("downloaded s3://%s/%s to %s: a single-object backup, not verified\n", *bucket, *key, *out)
			}
		}
	case "restore-preflight":
		if *bucket == "" || *key == "" || m.Suffix == "" {
			err = fmt.Errorf("--bucket, --key and --suffix are required")
			break
		}
		err = runPreflight(ctx, cfg, *key, m.Suffix, *termLog)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return true
}

// runPreflight checks a restore source and writes the verdict where the
// operator reads it: the container's termination message (ADR-014 amendment
// 2026-12-14, decision 3). A refusal is an error, so the Job fails with it.
func runPreflight(ctx context.Context, cfg backup.S3Config, key, suffix, termLog string) error {
	verified, entries, err := backup.Preflight(ctx, cfg, key, suffix)
	res := backup.NewPreflightResult(verified, entries, err)
	if werr := os.WriteFile(termLog, []byte(res.Encode()), 0o644); werr != nil {
		return fmt.Errorf("write the verdict to %s: %w (verdict: %s)", termLog, werr, res.Encode())
	}
	switch {
	case err != nil:
		return err
	case verified:
		fmt.Printf("preflight passed: the backup set s3://%s/%s verified, %d entries\n", cfg.Bucket, key, entries)
	default:
		fmt.Printf("preflight passed: s3://%s/%s is a single-object backup, not verified\n", cfg.Bucket, key)
	}
	return nil
}

// copyBinary copies this executable to dst, so a container whose image lacks
// it (the backup Job's slapcat container) can run the cutter.
func copyBinary(dst string) error {
	if dst == "" {
		return fmt.Errorf("--to is required")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// cutDump cuts the LDIF on r into parts in dir and writes the set's
// manifest.json there, completed from what the cutter learned.
func cutDump(r io.Reader, dir string, partSize int64, floor []string, m backup.Manifest) error {
	if dir == "" {
		return fmt.Errorf("--dir is required")
	}
	res, err := backup.CutWithFloor(r, partSize, floor, func(name string) (io.WriteCloser, error) {
		return os.Create(filepath.Join(dir, name))
	})
	if err != nil {
		return err
	}
	m.FormatVersion = backup.ManifestFormatVersion
	m.Parts, m.EntryCount, m.LDIFBytes, m.SourceContextCSN = res.Parts, res.EntryCount, res.LDIFBytes, res.ContextCSN
	if err := m.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, backup.ManifestName), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "cut %d entries, %d LDIF bytes into %d part(s) of at most %d bytes\n",
		res.EntryCount, res.LDIFBytes, len(res.Parts), partSize)
	return nil
}
