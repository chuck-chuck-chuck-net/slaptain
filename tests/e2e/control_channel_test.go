package e2e_test

import (
	"errors"
	"fmt"
	"net"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The operator's control channel on a TLS cluster (ADR-058).
//
// Two halves. The operator reports that it configures its pods over verified
// TLS (ControlChannelEncrypted=True/VerifiedTLS), and slapd refuses a plaintext
// bind as cn=admin,cn=config with confidentialityRequired (13) on every pod,
// read-write and read-only, because the init container set
// olcSecurity: simple_bind=1 on the config database. The same password over
// StartTLS is accepted on the same pod, so the refusal is about the transport,
// not the credential. Together with the rest of the suite, which needs the
// operator to have converged every pod's cn=config, this shows the operator
// reaches cn=config over TLS: a plaintext operator would be refused too.
//
// The fixture has TLS on (charts/slapd-mesh values: ldap.tls.enabled: true,
// which tests/e2e.sh does not override). A fixture without TLS fails the first
// assertion rather than skipping, because the claim under test would be absent.
//
// Ungated; restarts nothing and writes nothing.
var _ = Describe("control channel over TLS", Label("control-channel", "tls"), func() {

	It("reports ControlChannelEncrypted=True/VerifiedTLS on the fixture", func(ctx SpecContext) {
		Expect(fixtureTLS).To(BeTrue(),
			"the fixture SlapdCluster slapd must have spec.ldap.tls.enabled for this spec")
		Eventually(ctx, func(g Gomega) {
			sc := &ldapv1alpha1.SlapdCluster{}
			g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: "slapd", Namespace: namespace}, sc)).To(Succeed())
			cond := findCondition(sc.Status.Conditions, "ControlChannelEncrypted")
			g.Expect(cond).NotTo(BeNil(), "slapd must publish ControlChannelEncrypted")
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue), "message: %s", cond.Message)
			g.Expect(cond.Reason).To(Equal("VerifiedTLS"))
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
	})

	It("refuses a plaintext cn=config admin bind with 13 on every pod, and accepts it over StartTLS",
		func(ctx SpecContext) {
			Expect(fixtureTLS).To(BeTrue(),
				"the fixture SlapdCluster slapd must have spec.ldap.tls.enabled for this spec")
			sc := &ldapv1alpha1.SlapdCluster{}
			Expect(crdClient.Get(ctx, client.ObjectKey{Name: "slapd", Namespace: namespace}, sc)).To(Succeed())

			var pods []string
			for i := int32(0); i < sc.Spec.Replicas; i++ {
				pods = append(pods, fmt.Sprintf("slapd-%d", i))
			}
			for i := int32(0); i < sc.Spec.ReadReplicas; i++ {
				pods = append(pods, fmt.Sprintf("slapd-readonly-%d", i))
			}
			Expect(pods).NotTo(BeEmpty())

			for _, pod := range pods {
				By("binding as cn=admin,cn=config in plaintext on " + pod)
				bindErr := plaintextConfigBind(ctx, pod)
				Expect(ldap.IsErrorWithCode(bindErr, ldap.LDAPResultConfidentialityRequired)).To(BeTrue(),
					"pod %s: a plaintext bind as cn=admin,cn=config must be refused with "+
						"confidentialityRequired (13), got: %v", pod, bindErr)

				By("binding as cn=admin,cn=config after StartTLS on " + pod)
				conn := dialAnyPodEventually(ctx, pod, configAdminDN, rootPW)
				who, err := conn.WhoAmI(nil)
				conn.Close()
				Expect(err).NotTo(HaveOccurred(), "pod %s: whoami after the StartTLS bind", pod)
				Expect(who.AuthzID).To(Equal("dn:"+configAdminDN), "pod %s", pod)
			}
		})
})

// plaintextConfigBind makes one deliberate plaintext simple bind as the
// cn=config admin on pod and returns its result. Deliberately NOT bindAs.
// A failed dial or a network error is retried (a pod may be between
// connections); any LDAP result, success included, is the answer.
func plaintextConfigBind(ctx SpecContext, pod string) error {
	addr := anyPodAddr(pod)
	Expect(addr).NotTo(BeEmpty(), "E2E_NODE_IP and the pod's NodePort base must be set to dial %s", pod)
	var result error
	Eventually(ctx, func() error {
		c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}))
		if err != nil {
			return err
		}
		defer c.Close()
		c.SetTimeout(10 * time.Second)
		err = c.Bind(configAdminDN, rootPW)
		var le *ldap.Error
		if err != nil && (!errors.As(err, &le) || le.ResultCode == ldap.ErrorNetwork) {
			return err
		}
		result = err
		return nil
	}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
		"pod %s must answer a plaintext bind", pod)
	return result
}
