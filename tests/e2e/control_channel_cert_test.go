package e2e_test

import (
	"time"

	corev1 "k8s.io/api/core/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// A certificate the operator rejects (ADR-058).
//
// The operator verifies the client Service name <name>.<ns>.svc.<domain> on
// every connection to its pods. A second cluster gets a certificate from a CA
// its Secret carries, naming every pod's headless name and an unrelated name,
// but not that Service. The operator must say so on the cluster
// (ControlChannelEncrypted=False/CertificateRejected, with the verification
// error), and must not fall back to plaintext: slapd logs every plaintext bind
// as the cn=config admin it refuses, and the pod's log shows none. Then the
// Secret gets a certificate that names the Service, slapd is restarted to read
// it, and the condition returns to True/VerifiedTLS with nothing done to the
// CR or the operator.
//
// Ungated: one single-pod cluster of its own, created and deleted here.
var _ = Describe("control channel: a certificate without the client Service name",
	Label("control-channel", "tls", "control-channel-cert"), Ordered, func() {
		const (
			ccCluster = "slapd-ccbad"
			ccSecret  = "slapd-ccbad-tls"
			ccPod     = ccCluster + "-0"
		)

		var (
			srcImages      ldapv1alpha1.SlapdImages
			srcPullSecrets []corev1.LocalObjectReference
			domain         string
		)

		BeforeAll(func(ctx SpecContext) {
			src := &ldapv1alpha1.SlapdCluster{}
			Expect(crdClient.Get(ctx, client.ObjectKey{Name: "slapd", Namespace: namespace}, src)).To(Succeed())
			srcImages = src.Spec.Images
			srcPullSecrets = src.Spec.ImagePullSecrets
			domain = fixtureClusterDomain(ctx)
		})

		AfterAll(func(ctx SpecContext) {
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdCluster{
				ObjectMeta: metav1.ObjectMeta{Name: ccCluster, Namespace: namespace}})
			_ = k8sClient.CoreV1().Secrets(namespace).Delete(ctx, ccSecret, metav1.DeleteOptions{})
			deleteRestorePVCs(ctx, ccCluster)
		})

		controlChannel := func(ctx SpecContext, g Gomega) *metav1.Condition {
			sc := &ldapv1alpha1.SlapdCluster{}
			g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: ccCluster, Namespace: namespace}, sc)).To(Succeed())
			cond := findCondition(sc.Status.Conditions, "ControlChannelEncrypted")
			g.Expect(cond).NotTo(BeNil(), "%s must publish ControlChannelEncrypted", ccCluster)
			return cond
		}

		It("reports CertificateRejected, never dials plaintext, and recovers once the certificate names the Service",
			func(ctx SpecContext) {
				serviceFQDN := ccCluster + "." + namespace + ".svc." + domain
				headless := ccCluster + "-headless." + namespace + ".svc." + domain

				By("issuing a certificate for the pods' headless names, not the client Service")
				certPEM, keyPEM, caPEM, err := newCert(ccCluster,
					[]string{headless, "*." + headless, "unrelated.example.test"})
				Expect(err).NotTo(HaveOccurred())
				createTLSSecret(ctx, ccSecret, certPEM, keyPEM, caPEM)

				By("creating a single-pod TLS cluster that uses it")
				since := time.Now()
				Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdCluster{
					ObjectMeta: metav1.ObjectMeta{Name: ccCluster, Namespace: namespace},
					Spec: ldapv1alpha1.SlapdClusterSpec{
						Images:           srcImages,
						ImagePullSecrets: srcPullSecrets,
						Replicas:         1,
						Replication:      ldapv1alpha1.SlapdReplicationConfig{Enabled: false},
						LDAP: ldapv1alpha1.SlapdLDAPConfig{
							TLS: ldapv1alpha1.SlapdTLSConfig{Enabled: true, SecretName: ccSecret},
						},
						Persistence: ldapv1alpha1.SlapdPersistenceConfig{
							Config: ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
							Data:   ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
						},
					},
				})).To(Succeed())
				Eventually(ctx, func() bool { return podReady(k8sClient, namespace, ccPod) }).
					WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
					"%s must become Ready: slapd serves whatever certificate it is given", ccPod)

				By("reporting ControlChannelEncrypted=False/CertificateRejected with the verification error")
				Eventually(ctx, func(g Gomega) {
					cond := controlChannel(ctx, g)
					g.Expect(cond.Status).To(Equal(metav1.ConditionFalse), "message: %s", cond.Message)
					g.Expect(cond.Reason).To(Equal("CertificateRejected"))
					g.Expect(cond.Message).To(ContainSubstring(ccPod), "the message names the pod")
					g.Expect(cond.Message).To(ContainSubstring(serviceFQDN), "the message names the server name verified")
					g.Expect(cond.Message).To(ContainSubstring("x509"), "the message carries the verification error")
				}).WithTimeout(3 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

				By("holding the condition still: no status write while nothing changes")
				sc := &ldapv1alpha1.SlapdCluster{}
				Expect(crdClient.Get(ctx, client.ObjectKey{Name: ccCluster, Namespace: namespace}, sc)).To(Succeed())
				rv := sc.ResourceVersion
				Consistently(ctx, func(g Gomega) string {
					cur := &ldapv1alpha1.SlapdCluster{}
					g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: ccCluster, Namespace: namespace}, cur)).To(Succeed())
					return cur.ResourceVersion
				}).WithTimeout(75*time.Second).WithPolling(5*time.Second).Should(Equal(rv),
					"the SlapdCluster was written while its state did not change: a status write per pass is a reconcile storm")

				By("finding no plaintext cn=config admin bind in slapd's log")
				// slapd refuses it with confidentialityRequired and logs
				// "confidentiality required" at the default log level (stats).
				n, err := countInContainerLog(ctx, ccPod, "slapd", since, "confidentiality required")
				Expect(err).NotTo(HaveOccurred(), "read %s's slapd log", ccPod)
				Expect(n).To(BeZero(), "the operator fell back to a plaintext bind as cn=admin,cn=config")

				By("replacing the certificate with one that names the client Service")
				certPEM, keyPEM, caPEM, err = newClusterCert(ccCluster, namespace, domain)
				Expect(err).NotTo(HaveOccurred())
				sec, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, ccSecret, metav1.GetOptions{})
				Expect(err).NotTo(HaveOccurred())
				sec.Data = tlsSecretData(certPEM, keyPEM, caPEM)
				_, err = k8sClient.CoreV1().Secrets(namespace).Update(ctx, sec, metav1.UpdateOptions{})
				Expect(err).NotTo(HaveOccurred())

				By("restarting slapd, which reads its certificate at start")
				Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, ccPod, metav1.DeleteOptions{})).To(Succeed())

				By("reporting ControlChannelEncrypted=True/VerifiedTLS again")
				Eventually(ctx, func(g Gomega) {
					cond := controlChannel(ctx, g)
					g.Expect(cond.Status).To(Equal(metav1.ConditionTrue), "message: %s", cond.Message)
					g.Expect(cond.Reason).To(Equal("VerifiedTLS"))
				}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
			})
	})
