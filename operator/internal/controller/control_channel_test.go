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
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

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

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test-server"},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return ccPKI{
		caPEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		server: tls.Certificate{Certificate: [][]byte{srvDER}, PrivateKey: srvKey},
	}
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

// TestControlChannelVerdict pins the condition both ways (ADR-058 decision 4).
func TestControlChannelVerdict(t *testing.T) {
	status, reason, msg := controlChannelVerdict(true)
	if status != metav1.ConditionTrue || reason != "VerifiedTLS" {
		t.Errorf("TLS on: got %s/%s, want True/VerifiedTLS", status, reason)
	}
	if msg == "" {
		t.Error("TLS on: empty message")
	}
	status, reason, msg = controlChannelVerdict(false)
	if status != metav1.ConditionFalse || reason != "TLSDisabled" {
		t.Errorf("TLS off: got %s/%s, want False/TLSDisabled", status, reason)
	}
	for _, want := range []string{"cn=config admin bind", "replication credentials", "plaintext on the pod network"} {
		if !strings.Contains(msg, want) {
			t.Errorf("TLS off: message %q does not say %q", msg, want)
		}
	}
}
