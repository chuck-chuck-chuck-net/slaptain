/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

const (
	ccDomain     = "cluster.local"
	ccServiceDNS = "test-cluster.ns.svc.cluster.local"
	ccPodHost    = "test-cluster-0.test-cluster-headless.ns.svc.cluster.local"
	ccROPodHost  = "test-cluster-readonly-0.test-cluster-readonly-headless.ns.svc.cluster.local"
)

// ccPKI is a throwaway CA and one server certificate it signed for dnsName.
type ccPKI struct {
	caPEM  []byte
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	server tls.Certificate
}

func newCCPKI(t *testing.T, dnsName string) ccPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	pki := ccPKI{
		caPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		caCert: caCert,
		caKey:  caKey,
	}
	return newCCPKIWithCA(t, pki, dnsName, time.Hour)
}

// newCCPKIWithCA returns ca with a new server certificate for dnsName that
// expires validFor from now (negative: already expired).
func newCCPKIWithCA(t *testing.T, ca ccPKI, dnsName string, validFor time.Duration) ccPKI {
	t.Helper()
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test-server"},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(validFor),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, ca.caCert, &srvKey.PublicKey, ca.caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca.server = tls.Certificate{Certificate: [][]byte{srvDER}, PrivateKey: srvKey}
	return ca
}

// handshake runs a real TLS handshake between cfg and a server presenting
// srv, over loopback TCP, and returns the client's verdict.
func handshake(t *testing.T, cfg *tls.Config, srv tls.Certificate) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0",
		&tls.Config{Certificates: []tls.Certificate{srv}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_ = c.(*tls.Conn).Handshake()
		_ = c.Close()
	}()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), cfg)
	if err != nil {
		return err
	}
	return c.Close()
}

func ccCluster(tlsOn bool) *ldapv1alpha1.SlapdCluster {
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Name, sc.Namespace = "test-cluster", "ns"
	sc.Spec.LDAP.TLS.Enabled = tlsOn
	sc.Spec.LDAP.TLS.SecretName = "slapd-tls"
	return sc
}

// TestPodConnection pins ADR-058 decisions 1-4: with TLS on, every pod
// connection is ldaps on 1025 to the pod's own headless name, verified against
// ca.crt (or the system pool) with the client Service FQDN as the server name —
// the cluster's identity, read-write and read-only pods alike; with TLS off,
// ldap on 1024 and no TLS configuration at all.
func TestPodConnection(t *testing.T) {
	pki := newCCPKI(t, ccServiceDNS)

	cases := []struct {
		name      string
		host      string
		tlsOn     bool
		ca        []byte
		wantURL   string
		wantTLS   bool
		wantRoots bool
		wantErr   bool
	}{
		{name: "TLS on with ca.crt", host: ccPodHost, tlsOn: true, ca: pki.caPEM,
			wantURL: "ldaps://" + ccPodHost + ":1025", wantTLS: true, wantRoots: true},
		{name: "TLS on without ca.crt uses the system pool", host: ccPodHost, tlsOn: true,
			wantURL: "ldaps://" + ccPodHost + ":1025", wantTLS: true},
		{name: "TLS on, read-only pod: same server name as a read-write pod", host: ccROPodHost,
			tlsOn: true, ca: pki.caPEM,
			wantURL: "ldaps://" + ccROPodHost + ":1025", wantTLS: true, wantRoots: true},
		{name: "TLS off is plaintext on 1024", host: ccPodHost, tlsOn: false,
			wantURL: "ldap://" + ccPodHost + ":1024"},
		{name: "TLS off ignores a CA it was handed", host: ccPodHost, tlsOn: false, ca: pki.caPEM,
			wantURL: "ldap://" + ccPodHost + ":1024"},
		{name: "a ca.crt that holds no certificate is an error, not the system pool",
			host: ccPodHost, tlsOn: true, ca: []byte("not a pem"), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url, cfg, err := podConnection(ccCluster(tc.tlsOn), ccDomain, tc.host, tc.ca)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got url %q", url)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if url != tc.wantURL {
				t.Errorf("url = %q, want %q", url, tc.wantURL)
			}
			if !tc.wantTLS {
				if cfg != nil {
					t.Errorf("TLS off must carry no tls.Config, got %+v", cfg)
				}
				return
			}
			if cfg == nil {
				t.Fatal("TLS on must carry a tls.Config")
			}
			if cfg.InsecureSkipVerify {
				t.Error("InsecureSkipVerify must never be set for a same-cluster pod")
			}
			if cfg.ServerName != ccServiceDNS {
				t.Errorf("ServerName = %q, want the client Service FQDN %q", cfg.ServerName, ccServiceDNS)
			}
			if (cfg.RootCAs != nil) != tc.wantRoots {
				t.Errorf("RootCAs set = %v, want %v", cfg.RootCAs != nil, tc.wantRoots)
			}
		})
	}
}

// TestPodConnectionVerifies proves the returned configuration really verifies,
// by handshaking against servers that should and should not pass.
func TestPodConnectionVerifies(t *testing.T) {
	good := newCCPKI(t, ccServiceDNS)

	for _, host := range []string{ccPodHost, ccROPodHost} {
		_, cfg, err := podConnection(ccCluster(true), ccDomain, host, good.caPEM)
		if err != nil || cfg == nil {
			t.Fatalf("podConnection(%s): cfg=%v err=%v", host, cfg, err)
		}
		if err := handshake(t, cfg, good.server); err != nil {
			t.Errorf("dialling %s: a certificate carrying only the Service FQDN, signed by ca.crt, must verify: %v",
				host, err)
		}
	}

	foreign := newCCPKI(t, "other.ns.svc.cluster.local")
	_, cfg, _ := podConnection(ccCluster(true), ccDomain, ccPodHost, foreign.caPEM)
	if cfg == nil {
		t.Fatal("no tls.Config")
	}
	if err := handshake(t, cfg, foreign.server); err == nil {
		t.Error("a certificate carrying only a foreign name must fail verification")
	}

	_, cfg, _ = podConnection(ccCluster(true), ccDomain, ccPodHost, good.caPEM)
	untrusted := newCCPKI(t, ccServiceDNS)
	if err := handshake(t, cfg, untrusted.server); err == nil {
		t.Error("a certificate from a CA other than ca.crt must fail verification")
	}
}

// The reasons as users see them, spelled here rather than read from the
// package constants, so a renamed constant cannot move both sides at once.
const (
	wantVerifiedTLS  = "VerifiedTLS"
	wantTLSDisabled  = "TLSDisabled"
	wantCertRejected = "CertificateRejected"
	saysX509         = "x509"
)

// TestControlChannelVerdict pins the condition both ways (ADR-058 decision 4).
func TestControlChannelVerdict(t *testing.T) {
	status, reason, msg := controlChannelVerdict(true, nil, controlChannelObservation{})
	if status != metav1.ConditionTrue || reason != wantVerifiedTLS {
		t.Errorf("TLS on: got %s/%s, want True/VerifiedTLS", status, reason)
	}
	if msg == "" {
		t.Error("TLS on: empty message")
	}
	status, reason, msg = controlChannelVerdict(false, nil, controlChannelObservation{})
	if status != metav1.ConditionFalse || reason != wantTLSDisabled {
		t.Errorf("TLS off: got %s/%s, want False/TLSDisabled", status, reason)
	}
	for _, want := range []string{"cn=config admin bind", "replication credentials", "plaintext on the pod network"} {
		if !strings.Contains(msg, want) {
			t.Errorf("TLS off: message %q does not say %q", msg, want)
		}
	}
}

// TestControlChannelVerdictRejection pins how a certificate rejection enters
// and leaves the condition: a rejection seen this pass wins; a verified dial
// clears it; a pass that dialled nothing keeps it; TLS off overrides all.
func TestControlChannelVerdictRejection(t *testing.T) {
	const rejected = "pod p-0: the certificate failed verification for svc: x509: …"
	standing := &metav1.Condition{Type: controlChannelCondition, Status: metav1.ConditionFalse,
		Reason: wantCertRejected, Message: rejected}
	verified := &metav1.Condition{Type: controlChannelCondition, Status: metav1.ConditionTrue,
		Reason: wantVerifiedTLS, Message: "verified"}

	cases := []struct {
		name       string
		tlsOn      bool
		prev       *metav1.Condition
		obs        controlChannelObservation
		wantStatus metav1.ConditionStatus
		wantReason string
		wantMsg    string
	}{
		{name: "a rejection this pass is reported", tlsOn: true, prev: verified,
			obs:        controlChannelObservation{rejection: rejected},
			wantStatus: metav1.ConditionFalse, wantReason: wantCertRejected, wantMsg: rejected},
		{name: "a rejection wins over another pod that verified", tlsOn: true, prev: verified,
			obs:        controlChannelObservation{rejection: rejected, verified: true},
			wantStatus: metav1.ConditionFalse, wantReason: wantCertRejected, wantMsg: rejected},
		{name: "a verified dial clears a standing rejection", tlsOn: true, prev: standing,
			obs:        controlChannelObservation{verified: true},
			wantStatus: metav1.ConditionTrue, wantReason: wantVerifiedTLS},
		{name: "a pass that dialled nothing keeps a standing rejection", tlsOn: true, prev: standing,
			wantStatus: metav1.ConditionFalse, wantReason: wantCertRejected, wantMsg: rejected},
		{name: "a pass that dialled nothing states the posture", tlsOn: true, prev: verified,
			wantStatus: metav1.ConditionTrue, wantReason: wantVerifiedTLS},
		{name: "TLS off replaces a standing rejection", tlsOn: false, prev: standing,
			wantStatus: metav1.ConditionFalse, wantReason: wantTLSDisabled},
		{name: "TLS off ignores an observation", tlsOn: false, prev: nil,
			obs:        controlChannelObservation{rejection: rejected},
			wantStatus: metav1.ConditionFalse, wantReason: wantTLSDisabled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, reason, msg := controlChannelVerdict(tc.tlsOn, tc.prev, tc.obs)
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Errorf("got %s/%s, want %s/%s", status, reason, tc.wantStatus, tc.wantReason)
			}
			if tc.wantMsg != "" && msg != tc.wantMsg {
				t.Errorf("message = %q, want %q", msg, tc.wantMsg)
			}
		})
	}
}

// dialPodError is what dialPod returns for a failed handshake: go-ldap's
// network error, wrapped once more with the URL.
func dialPodError(err error) error {
	return fmt.Errorf("dial ldaps://%s:1025: %w", ccPodHost, ldap.NewError(ldap.ErrorNetwork, err))
}

// TestCertificateRejection classifies real handshake failures, wrapped as
// dialPod wraps them, and the errors that are not verification failures.
func TestCertificateRejection(t *testing.T) {
	good := newCCPKI(t, ccServiceDNS)
	_, cfg, err := podConnection(ccCluster(true), ccDomain, ccPodHost, good.caPEM)
	if err != nil {
		t.Fatal(err)
	}

	wrongName := handshake(t, cfg, newCCPKIWithCA(t, good, "other.ns.svc.cluster.local", time.Hour).server)
	unknownCA := handshake(t, cfg, newCCPKI(t, ccServiceDNS).server)
	expired := handshake(t, cfg, newCCPKIWithCA(t, good, ccServiceDNS, -time.Minute).server)
	for name, e := range map[string]error{"wrong name": wrongName, "unknown CA": unknownCA, "expired": expired} {
		if e == nil {
			t.Fatalf("%s: the handshake must fail for this test to mean anything", name)
		}
	}

	cases := []struct {
		name     string
		err      error
		wantOK   bool
		wantSays []string
	}{
		{name: "certificate without the Service name", err: dialPodError(wrongName), wantOK: true,
			wantSays: []string{saysX509, "other.ns.svc.cluster.local"}},
		{name: "certificate from another CA", err: dialPodError(unknownCA), wantOK: true,
			wantSays: []string{saysX509, "unknown authority"}},
		{name: "expired certificate", err: dialPodError(expired), wantOK: true,
			wantSays: []string{saysX509, "expired"}},
		{name: "connection refused", err: dialPodError(&net.OpError{Op: "dial", Net: "tcp",
			Err: errors.New("connect: connection refused")})},
		{name: "missing TLS Secret", err: fmt.Errorf("dial %s: %w: %q", ccPodHost, errNoTLSSecret, "slapd-tls")},
		{name: "a bind refused", err: ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials"))},
		{name: "no error at all", err: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, ok := certificateRejection("test-cluster-0", ccServiceDNS, tc.err)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (message %q)", ok, tc.wantOK, msg)
			}
			if !ok {
				return
			}
			for _, want := range append([]string{"test-cluster-0", ccServiceDNS}, tc.wantSays...) {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q does not say %q", msg, want)
				}
			}
		})
	}
}

// TestCertificateRejectionIsStable: the message for the same certificate must
// be the same on every pass, or every reconcile rewrites the condition. An
// expired certificate's x509 error carries the current time, so this is not
// free.
func TestCertificateRejectionIsStable(t *testing.T) {
	good := newCCPKI(t, ccServiceDNS)
	_, cfg, _ := podConnection(ccCluster(true), ccDomain, ccPodHost, good.caPEM)
	srv := newCCPKIWithCA(t, good, ccServiceDNS, -time.Minute).server

	first, ok := certificateRejection("test-cluster-0", ccServiceDNS, dialPodError(handshake(t, cfg, srv)))
	if !ok {
		t.Fatal("an expired certificate must be a rejection")
	}
	time.Sleep(1100 * time.Millisecond)
	second, _ := certificateRejection("test-cluster-0", ccServiceDNS, dialPodError(handshake(t, cfg, srv)))
	if first != second {
		t.Errorf("the message changed between passes:\n  %s\n  %s", first, second)
	}
}
