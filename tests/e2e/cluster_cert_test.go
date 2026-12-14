package e2e_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"time"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Certificates for throwaway SlapdClusters.
//
// A cluster with TLS on needs a certificate for its own names (ADR-058): the
// operator verifies the client Service name <name>.<ns>.svc.<domain> on every
// pod, and in-cluster syncrepl verifies <pod>.<name>-headless.<ns>.svc.<domain>.
// The fixture's slapd-tls names `slapd` only, so a cluster of another name that
// uses it is refused by the operator on every pod. Each throwaway cluster
// gets its own CA and leaf, the same SAN set tests/gencert.sh writes.

// newClusterCert returns tls.crt, tls.key and ca.crt for cluster in ns.
func newClusterCert(cluster, ns, domain string) (certPEM, keyPEM, caPEM []byte, err error) {
	return newCert(cluster, clusterSANs(cluster, ns, domain))
}

// clusterSANs is the SAN set tests/gencert.sh writes for cluster: its client
// and read-only Services, short and qualified, and every pod's headless name.
func clusterSANs(cluster, ns, domain string) []string {
	var sans []string
	for _, svc := range []string{cluster, cluster + "-readonly"} {
		headless := svc + "-headless." + ns + ".svc." + domain
		sans = append(sans, svc, svc+"."+ns, svc+"."+ns+".svc", svc+"."+ns+".svc."+domain,
			headless, "*."+headless)
	}
	return sans
}

// newCert returns a fresh CA and a leaf it signed for sans, all PEM.
func newCert(cn string, sans []string) (certPEM, keyPEM, caPEM []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn + "-test-ca"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(7 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, nil, nil, err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     sans,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		nil
}

// clusterDomainFromSANs reads the cluster DNS domain off a certificate's SANs:
// the remainder after "<cluster>.<ns>.svc.".
func clusterDomainFromSANs(sans []string, cluster, ns string) (string, bool) {
	prefix := cluster + "." + ns + ".svc."
	for _, san := range sans {
		if domain, ok := strings.CutPrefix(san, prefix); ok && domain != "" {
			return domain, true
		}
	}
	return "", false
}

// fixtureClusterDomain is the cluster DNS domain as the fixture's certificate
// names it. tests/gencert.sh discovered it when it wrote slapd-tls, and the
// operator verifies the Service name in that same domain, so this is the
// domain a new certificate must use.
func fixtureClusterDomain(ctx context.Context) string {
	sec, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, "slapd-tls", metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "read the fixture's slapd-tls Secret")
	block, _ := pem.Decode(sec.Data[corev1.TLSCertKey])
	Expect(block).NotTo(BeNil(), "slapd-tls tls.crt is not PEM")
	leaf, err := x509.ParseCertificate(block.Bytes)
	Expect(err).NotTo(HaveOccurred())
	domain, ok := clusterDomainFromSANs(leaf.DNSNames, "slapd", namespace)
	Expect(ok).To(BeTrue(), "no SAN slapd.%s.svc.<domain> in slapd-tls: %v", namespace, leaf.DNSNames)
	return domain
}

// createClusterTLSSecret writes a kubernetes.io/tls Secret secretName holding a
// fresh CA and a certificate for cluster's own names. Delete it in AfterAll.
func createClusterTLSSecret(ctx context.Context, cluster, secretName string) {
	certPEM, keyPEM, caPEM, err := newClusterCert(cluster, namespace, fixtureClusterDomain(ctx))
	Expect(err).NotTo(HaveOccurred())
	createTLSSecret(ctx, secretName, certPEM, keyPEM, caPEM)
}

// createTLSSecret writes a kubernetes.io/tls Secret secretName holding the
// given material, replacing any previous Secret of that name.
func createTLSSecret(ctx context.Context, secretName string, certPEM, keyPEM, caPEM []byte) {
	// a run that failed and kept its evidence may have left the previous one
	_ = k8sClient.CoreV1().Secrets(namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	_, err := k8sClient.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
		Type:       corev1.SecretTypeTLS,
		Data:       tlsSecretData(certPEM, keyPEM, caPEM),
	}, metav1.CreateOptions{})
	Expect(err).NotTo(HaveOccurred(), fmt.Sprintf("create TLS Secret %s", secretName))
}

func tlsSecretData(certPEM, keyPEM, caPEM []byte) map[string][]byte {
	return map[string][]byte{
		corev1.TLSCertKey:              certPEM,
		corev1.TLSPrivateKeyKey:        keyPEM,
		corev1.ServiceAccountRootCAKey: caPEM,
	}
}
