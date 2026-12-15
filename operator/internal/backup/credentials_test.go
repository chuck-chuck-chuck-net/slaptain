/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package backup

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// ADR-014 amendment 2026-12-14, decision 4: credentials have a source.

const testSecretKey = "example-secret-key"

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestCredentialsProvider(t *testing.T) {
	keys := map[string]string{envAccessKeyID: testAccessKeyID, envSecretAccessKey: testSecretKey}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	huawei := map[string]string{envHCCredentialsURI: "http://127.0.0.1:1/v1/credentials", envHCTokenFile: tokenFile}
	cases := []struct {
		name      string
		source    string
		env       map[string]string
		wantErr   string // substring; "" = no error
		wantNil   bool   // the SDK's default chain
		wantKeyID string // a static provider's key id
	}{
		{"unset is secret", "", keys, "", false, testAccessKeyID},
		{"source secret", CredentialsSecret, keys, "", false, testAccessKeyID},
		{"secret without keys", CredentialsSecret, nil, envAccessKeyID, false, ""},
		{"secret with one key", CredentialsSecret, map[string]string{envAccessKeyID: "A"}, envSecretAccessKey, false, ""},
		{"aws is the default chain", CredentialsAWS, nil, "", true, ""},
		{"aws ignores static keys in the environment it does not set", CredentialsAWS, keys, "", true, ""},
		{"huawei", CredentialsHuaweiCCEPodIdentity, huawei, "", false, ""},
		{"huawei without the endpoint", CredentialsHuaweiCCEPodIdentity,
			map[string]string{envHCTokenFile: tokenFile}, envHCCredentialsURI, false, ""},
		{"huawei without the token file", CredentialsHuaweiCCEPodIdentity,
			map[string]string{envHCCredentialsURI: "http://x"}, envHCTokenFile, false, ""},
		{"unknown", "gcp", keys, `unknown credentials source "gcp"`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := credentialsProvider(tc.source, envOf(tc.env), http.DefaultClient)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if p != nil {
					t.Fatalf("provider = %T, want nil (the SDK's default chain)", p)
				}
				return
			}
			if p == nil {
				t.Fatal("provider = nil, want one")
			}
			if tc.wantKeyID != "" {
				c, err := p.Retrieve(context.Background())
				if err != nil || c.AccessKeyID != tc.wantKeyID || c.SecretAccessKey != testSecretKey {
					t.Fatalf("Retrieve = %+v, %v; want key id %q", c, err, tc.wantKeyID)
				}
			}
			if tc.source == CredentialsHuaweiCCEPodIdentity {
				if _, ok := p.(*aws.CredentialsCache); !ok {
					t.Fatalf("provider = %T, want it wrapped in aws.CredentialsCache", p)
				}
			}
		})
	}
}

// fakePodIdentity answers like the platform's credentials endpoint: statuses
// in order, then the last one for every further request.
type fakePodIdentity struct {
	statuses []int
	body     string
	calls    atomic.Int32
	t        *testing.T
}

func (f *fakePodIdentity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := int(f.calls.Add(1)) - 1
	if r.Method != http.MethodPost {
		f.t.Errorf("method %s, want POST", r.Method)
	}
	if got := r.Header.Get("Authorization"); got != "the-token" {
		f.t.Errorf("Authorization %q, want the token file's content without whitespace and without a scheme", got)
	}
	if b, _ := io.ReadAll(r.Body); string(b) != "{}" {
		f.t.Errorf("body %q, want {}", b)
	}
	st := f.statuses[min(n, len(f.statuses)-1)]
	w.WriteHeader(st)
	if st == http.StatusOK {
		_, _ = io.WriteString(w, f.body)
	}
}

const podIdentityOK = `{"credentials":{"accessKeyId":"HCAKID12345","secretAccessKey":"hc-secret",` +
	`"securityToken":"hc-token","expiration":"2026-12-15T15:04:05.123Z"}}`

func newTestPodIdentity(t *testing.T, f *fakePodIdentity) *podIdentityProvider {
	t.Helper()
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("  the-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &podIdentityProvider{uri: srv.URL + "/v1/credentials", tokenFile: tokenFile,
		client: srv.Client(), attempts: 5, backoff: func(int) time.Duration { return 0 }}
}

func TestPodIdentityProvider(t *testing.T) {
	t.Run("maps the response", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{200}, body: podIdentityOK}
		c, err := newTestPodIdentity(t, f).Retrieve(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := aws.Credentials{AccessKeyID: "HCAKID12345", SecretAccessKey: "hc-secret", SessionToken: "hc-token",
			Source: CredentialsHuaweiCCEPodIdentity, CanExpire: true,
			Expires: time.Date(2026, 12, 15, 15, 4, 5, 123e6, time.UTC)}
		if !c.Expires.Equal(want.Expires) {
			t.Fatalf("Expires = %v, want %v", c.Expires, want.Expires)
		}
		c.Expires = want.Expires
		if c != want {
			t.Fatalf("Retrieve = %+v, want %+v", c, want)
		}
	})
	t.Run("retries a 500, then succeeds", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{500, 503, 200}, body: podIdentityOK}
		if _, err := newTestPodIdentity(t, f).Retrieve(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := f.calls.Load(); n != 3 {
			t.Fatalf("%d requests, want 3", n)
		}
	})
	t.Run("retries throttling", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{429, 200}, body: podIdentityOK}
		if _, err := newTestPodIdentity(t, f).Retrieve(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("gives up after its attempts", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{500}}
		_, err := newTestPodIdentity(t, f).Retrieve(context.Background())
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("err = %v, want one naming the status", err)
		}
		if n := f.calls.Load(); n != 5 {
			t.Fatalf("%d requests, want 5", n)
		}
	})
	t.Run("a 4xx is not retried", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{403}}
		_, err := newTestPodIdentity(t, f).Retrieve(context.Background())
		if err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("err = %v, want one naming 403", err)
		}
		if n := f.calls.Load(); n != 1 {
			t.Fatalf("%d requests, want 1", n)
		}
	})
	t.Run("a connection error is retried", func(t *testing.T) {
		p := newTestPodIdentity(t, &fakePodIdentity{statuses: []int{200}, body: podIdentityOK})
		p.uri = "http://127.0.0.1:1/v1/credentials" // nothing listens
		var tries int
		p.backoff = func(int) time.Duration { tries++; return 0 }
		if _, err := p.Retrieve(context.Background()); err == nil {
			t.Fatal("want an error")
		}
		if tries != 4 {
			t.Fatalf("%d backoffs, want 4 (5 attempts)", tries)
		}
	})
	// Throttled, the endpoint has been seen to answer with bare text where the
	// status line belongs ("The request is too frequent. Please try again
	// later!"). net/http fails Do with "malformed HTTP response" and no
	// response, which must be retried like any other transport error.
	t.Run("a malformed throttle answer is retried", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		var conns atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				n := conns.Add(1)
				go func() {
					defer func() { _ = c.Close() }()
					buf := make([]byte, 4096)
					_, _ = c.Read(buf) // the request; its content is checked elsewhere
					if n == 1 {
						_, _ = io.WriteString(c, "The request is too frequent. Please try again later!\r\n")
						return
					}
					_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"+
						"Content-Length: %d\r\nConnection: close\r\n\r\n%s", len(podIdentityOK), podIdentityOK)
				}()
			}
		}()
		p := newTestPodIdentity(t, &fakePodIdentity{statuses: []int{200}, body: podIdentityOK})
		p.uri = "http://" + ln.Addr().String() + "/v1/credentials"
		p.client = &http.Client{}
		c, err := p.Retrieve(context.Background())
		if err != nil {
			t.Fatalf("Retrieve: %v", err)
		}
		if c.AccessKeyID != "HCAKID12345" {
			t.Fatalf("AccessKeyID %q", c.AccessKeyID)
		}
		if n := conns.Load(); n != 2 {
			t.Fatalf("%d connections, want 2 (one throttled, one answered)", n)
		}
	})
	t.Run("a response without keys is an error", func(t *testing.T) {
		f := &fakePodIdentity{statuses: []int{200}, body: `{"credentials":{"accessKeyId":"A"}}`}
		if _, err := newTestPodIdentity(t, f).Retrieve(context.Background()); err == nil {
			t.Fatal("want an error")
		}
	})
}

func TestParsePodIdentityExpiration(t *testing.T) {
	cases := []struct {
		in      string
		want    time.Time
		wantErr bool
	}{
		{"2026-12-15T15:04:05.123Z", time.Date(2026, 12, 15, 15, 4, 5, 123e6, time.UTC), false},
		{"2026-12-15T15:04:05Z", time.Date(2026, 12, 15, 15, 4, 5, 0, time.UTC), false},
		{"2026-12-15T17:04:05.000+02:00", time.Date(2026, 12, 15, 15, 4, 5, 0, time.UTC), false},
		{"", time.Time{}, true},
		{"15.12.2026 15:04", time.Time{}, true},
	}
	for _, tc := range cases {
		got, err := parsePodIdentityExpiration(tc.in)
		if (err != nil) != tc.wantErr || !got.Equal(tc.want) {
			t.Errorf("parsePodIdentityExpiration(%q) = %v, %v; want %v, error %v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

// Every Job logs the principal it obtained; never a secret.
func TestPrincipalLine(t *testing.T) {
	c := aws.Credentials{AccessKeyID: "ASIAEXAMPLEKEY", SecretAccessKey: "s3cr3t", SessionToken: "t0ken",
		CanExpire: true, Expires: time.Date(2026, 12, 15, 15, 4, 5, 0, time.UTC)}
	got := principalLine(CredentialsHuaweiCCEPodIdentity, c)
	want := "credentials: source=huawei-cce-pod-identity accessKeyID=ASIA… expires=2026-12-15T15:04:05Z"
	if got != want {
		t.Fatalf("principalLine = %q, want %q", got, want)
	}
	for _, secret := range []string{"s3cr3t", "t0ken", "ASIAE"} {
		if strings.Contains(got, secret) {
			t.Fatalf("principalLine %q reveals %q", got, secret)
		}
	}
	static := principalLine("", aws.Credentials{AccessKeyID: "AK"})
	if static != "credentials: source=secret accessKeyID=AK… expires=never" {
		t.Fatalf("principalLine(static) = %q", static)
	}
}
