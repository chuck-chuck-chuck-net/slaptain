/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package backup

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// ADR-014 amendment 2026-12-14, decision 5: addressing and encryption are
// settings. The requests the store sees, captured before they leave.

type capturedRequest struct {
	method, host, path string
	header             http.Header
}

const (
	testEndpoint     = "http://s3.example"
	testEndpointPort = "http://s3.example:7070"
	testPathStyleKey = "/bkt/k/part-0001.ldif.gz"
	testAccessKeyID  = "AKIDEXAMPLE"
)

// captureTransport answers every request with status and records it.
type captureTransport struct {
	mu     sync.Mutex
	reqs   []capturedRequest
	status int
}

func (c *captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.reqs = append(c.reqs, capturedRequest{r.Method, r.URL.Host, r.URL.Path, r.Header.Clone()})
	c.mu.Unlock()
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	st := c.status
	if st == 0 {
		st = http.StatusOK
	}
	return &http.Response{StatusCode: st, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func (c *captureTransport) last(method string) capturedRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range slices.Backward(c.reqs) {
		if r.method == method {
			return r
		}
	}
	return capturedRequest{}
}

func captureStore(t *testing.T, cfg S3Config) (*store, *captureTransport) {
	t.Helper()
	t.Setenv(envAccessKeyID, testAccessKeyID)
	t.Setenv(envSecretAccessKey, testSecretKey)
	ct := &captureTransport{}
	cfg.httpClient = &http.Client{Transport: ct}
	if cfg.Bucket == "" {
		cfg.Bucket = "bkt"
	}
	if cfg.Region == "" {
		cfg.Region = "region-1"
	}
	st, err := newStore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return st, ct
}

func putOne(t *testing.T, st *store) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "part")
	if err := os.WriteFile(f, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.putFile(context.Background(), "k/part-0001.ldif.gz", f); err != nil {
		t.Fatal(err)
	}
}

func TestAddressing(t *testing.T) {
	cases := []struct {
		name, endpoint, addressing string
		wantHost, wantPath         string
	}{
		{"unset, custom endpoint: path-style, as before", testEndpointPort, "",
			"s3.example:7070", testPathStyleKey},
		{"path, custom endpoint", testEndpointPort, AddressingPath,
			"s3.example:7070", testPathStyleKey},
		{"virtual, custom endpoint", testEndpointPort, AddressingVirtual,
			"bkt.s3.example:7070", "/k/part-0001.ldif.gz"},
		{"unset, AWS: the SDK's virtual-hosted style, as before", "", "",
			"bkt.s3.region-1.amazonaws.com", "/k/part-0001.ldif.gz"},
		{"path, AWS", "", AddressingPath,
			"s3.region-1.amazonaws.com", testPathStyleKey},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ct := captureStore(t, S3Config{Endpoint: tc.endpoint, Addressing: tc.addressing})
			putOne(t, st)
			got := ct.last(http.MethodPut)
			if got.host != tc.wantHost || got.path != tc.wantPath {
				t.Fatalf("PUT %s%s, want %s%s", got.host, got.path, tc.wantHost, tc.wantPath)
			}
		})
	}
}

func TestServerSideEncryption(t *testing.T) {
	const sseHeader, keyHeader = "X-Amz-Server-Side-Encryption", "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"
	t.Run("unset sends no encryption header", func(t *testing.T) {
		st, ct := captureStore(t, S3Config{Endpoint: testEndpoint})
		putOne(t, st)
		h := ct.last(http.MethodPut).header
		if h.Get(sseHeader) != "" || h.Get(keyHeader) != "" {
			t.Fatalf("unset sent %q / %q", h.Get(sseHeader), h.Get(keyHeader))
		}
	})
	t.Run("kms with a key id", func(t *testing.T) {
		key := "arn:aws:kms:region-1:000000000000:key/1234abcd-12ab-34cd-56ef-1234567890ab"
		st, ct := captureStore(t, S3Config{Endpoint: testEndpoint, SSE: SSEKMS, SSEKMSKeyID: key})
		putOne(t, st)
		h := ct.last(http.MethodPut).header
		if h.Get(sseHeader) != "aws:kms" || h.Get(keyHeader) != key {
			t.Fatalf("PUT sent %q / %q, want aws:kms / the key id as given", h.Get(sseHeader), h.Get(keyHeader))
		}
		// Reads need no header: the store decrypts.
		body, err := st.GetObject(context.Background(), "k/part-0001.ldif.gz")
		if err != nil {
			t.Fatal(err)
		}
		_ = body.Close()
		g := ct.last(http.MethodGet).header
		if g.Get(sseHeader) != "" || g.Get(keyHeader) != "" {
			t.Fatalf("GET sent %q / %q, want neither", g.Get(sseHeader), g.Get(keyHeader))
		}
	})
	t.Run("kms without a key id", func(t *testing.T) {
		st, ct := captureStore(t, S3Config{Endpoint: testEndpoint, SSE: SSEKMS})
		putOne(t, st)
		h := ct.last(http.MethodPut).header
		if h.Get(sseHeader) != "aws:kms" || h.Get(keyHeader) != "" {
			t.Fatalf("PUT sent %q / %q, want aws:kms and no key id", h.Get(sseHeader), h.Get(keyHeader))
		}
	})
}

// A Job logs the principal it obtained at start. For the aws source it also
// asks STS who that is; STS failing is reported, never fatal.
func TestNewStoreLogsThePrincipal(t *testing.T) {
	t.Run("secret", func(t *testing.T) {
		var log bytes.Buffer
		captureStore(t, S3Config{Endpoint: testEndpoint, Log: &log})
		want := "credentials: source=secret accessKeyID=AKID… expires=never\n"
		if log.String() != want {
			t.Fatalf("log %q, want %q", log.String(), want)
		}
	})
	t.Run("aws, STS refusing", func(t *testing.T) {
		var log bytes.Buffer
		// The default chain finds the keys in the environment here; in a Job
		// it finds the pod's identity.
		t.Setenv(envAccessKeyID, testAccessKeyID)
		t.Setenv(envSecretAccessKey, testSecretKey)
		ct := &captureTransport{status: http.StatusForbidden}
		if _, err := newStore(context.Background(), S3Config{Bucket: "b", Region: "region-1",
			CredentialsSource: CredentialsAWS, Log: &log, httpClient: &http.Client{Transport: ct}}); err != nil {
			t.Fatalf("newStore failed on STS: %v", err)
		}
		out := log.String()
		if !strings.Contains(out, "credentials: source=aws accessKeyID=AKID…") ||
			!strings.Contains(out, "caller identity: not available") {
			t.Fatalf("log %q", out)
		}
	})
	t.Run("credentials that cannot be obtained fail at start", func(t *testing.T) {
		var log bytes.Buffer
		t.Setenv(envAccessKeyID, "")
		t.Setenv(envSecretAccessKey, "")
		_, err := newStore(context.Background(), S3Config{Bucket: "b", Log: &log})
		if err == nil || !strings.Contains(err.Error(), envAccessKeyID) {
			t.Fatalf("err = %v", err)
		}
	})
}

// Since early 2025 the SDK adds a CRC32 to every upload by default, as a
// header or as an aws-chunked body with a trailer, and asks for checksum
// validation on every download. Some S3-compatible stores refuse such uploads
// (XAmzContentSHA256Mismatch). The client asks for checksums only where an
// operation requires them: integrity is the manifest's sha256 per part,
// checked before any restore, end to end rather than per request.
func TestNoChecksumUnlessRequired(t *testing.T) {
	for _, endpoint := range []string{testEndpoint, "https://s3.example", ""} {
		t.Run("endpoint "+endpoint, func(t *testing.T) {
			st, ct := captureStore(t, S3Config{Endpoint: endpoint})
			putOne(t, st)
			put := ct.last(http.MethodPut).header
			for k := range put {
				if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Amz-Checksum-") {
					t.Errorf("PUT sends %s: %q", k, put.Get(k))
				}
			}
			for _, k := range []string{"X-Amz-Sdk-Checksum-Algorithm", "X-Amz-Trailer", "X-Amz-Decoded-Content-Length"} {
				if v := put.Get(k); v != "" {
					t.Errorf("PUT sends %s: %q", k, v)
				}
			}
			if v := put.Get("Content-Encoding"); strings.Contains(v, "aws-chunked") {
				t.Errorf("PUT body is aws-chunked (Content-Encoding %q)", v)
			}
			if v := put.Get("X-Amz-Content-Sha256"); strings.HasPrefix(v, "STREAMING-") {
				t.Errorf("PUT payload is streamed with a trailer (X-Amz-Content-Sha256 %q)", v)
			}

			if rc, err := st.GetObject(context.Background(), "k/part-0001.ldif.gz"); err == nil {
				_ = rc.Close()
			}
			if v := ct.last(http.MethodGet).header.Get("X-Amz-Checksum-Mode"); v != "" {
				t.Errorf("GET asks for checksum validation (X-Amz-Checksum-Mode %q)", v)
			}
		})
	}
}
