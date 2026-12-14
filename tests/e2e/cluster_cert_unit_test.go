package e2e_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

// A throwaway SlapdCluster needs a certificate for its OWN names: the operator
// verifies the client Service name on every pod (ADR-058), and in-cluster
// syncrepl verifies the pod's headless name (tls_reqcert=demand). The fixture's
// certificate names `slapd` only, so a cluster that uses it under another name is refused.
func TestNewClusterCertVerifiesForItsOwnNames(t *testing.T) {
	certPEM, keyPEM, caPEM, err := newClusterCert("slapd-rr", "ns", "example.test")
	if err != nil {
		t.Fatalf("newClusterCert: %v", err)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("tls.crt and tls.key do not form a pair: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("ca.crt holds no certificate")
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		t.Fatal("tls.crt is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"slapd-rr.ns.svc.example.test",                     // the operator's ServerName
		"slapd-rr-1.slapd-rr-headless.ns.svc.example.test", // in-cluster syncrepl
		"slapd-rr-readonly-0.slapd-rr-readonly-headless.ns.svc.example.test",
	} {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// and not for the fixture's names: a certificate for every cluster would
	// hide exactly the mismatch this exists to remove
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "slapd.ns.svc.example.test", Roots: roots}); err == nil {
		t.Error("the certificate verifies for the fixture's Service name too")
	}
}

func TestClusterDomainFromSANs(t *testing.T) {
	got, ok := clusterDomainFromSANs([]string{"slapd", "slapd.ns", "*.slapd-headless.ns.svc.k8s.example", "slapd.ns.svc.k8s.example"}, "slapd", "ns")
	if !ok || got != "k8s.example" {
		t.Fatalf("got (%q, %v), want (k8s.example, true)", got, ok)
	}
	if _, ok := clusterDomainFromSANs([]string{"slapd", "slapd.ns"}, "slapd", "ns"); ok {
		t.Fatal("found a domain where no SAN carries one")
	}
}
