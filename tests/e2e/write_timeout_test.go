package e2e_test

import (
	"context"
	"fmt"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// spec.tuning.writeTimeout, end to end (ADR-056 decision 5).
//
// olcWriteTimeout is an ordinary converged tunable (ADR-024 R1): the operator
// writes it to every running slapd, read-write and read-only, and a change
// takes effect without a restart. What this pins:
//
//  1. setting the field to 60s puts olcWriteTimeout: 60 on every pod, and no
//     pod is replaced or restarted and no pod template changes;
//  2. clearing the field takes the attribute off every pod, again with no
//     restart.
//
// Ungated, restarts nothing, and leaves the field as it found it. Run it alone
// with E2E_LABEL_FILTER=write-timeout.
var _ = Describe("spec.tuning.writeTimeout converges live", Label("write-timeout"), Ordered, func() {

	const convergeBudget = 3 * time.Minute

	var (
		allPods    []string
		identities map[string]string
		revisions  map[string]string
	)

	BeforeAll(func(ctx SpecContext) {
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed())
		if sc.Spec.Tuning.WriteTimeout != nil {
			Skip("the fixture already sets spec.tuning.writeTimeout; this spec starts from unset")
		}

		allPods = rwPodNames(ctx, "slapd")
		Expect(allPods).NotTo(BeEmpty())
		for i := int32(0); i < sc.Spec.ReadReplicas; i++ {
			allPods = append(allPods, fmt.Sprintf("slapd-readonly-%d", i))
		}

		waitClusterSettled(ctx)
		By("asserting no pod carries a write timeout to begin with")
		for pod, live := range liveWriteTimeouts(ctx) {
			Expect(writeTimeoutUnset(live)).To(BeTrue(),
				"%s starts with olcWriteTimeout %v; this spec needs slapd's default", pod, live)
		}
		identities = podIdentities(ctx, allPods)
		revisions = statefulSetRevisions(ctx)
	}, NodeTimeout(15*time.Minute))

	AfterAll(func(ctx SpecContext) {
		// Belt for a failed run; a green one cleared the field in its last
		// spec. Non-asserting, so a failure reports its own cause.
		sc := &ldapv1alpha1.SlapdCluster{}
		if err := crdClient.Get(ctx, nsName(namespace, "slapd"), sc); err != nil {
			return
		}
		if sc.Spec.Tuning.WriteTimeout != nil {
			GinkgoLogr.Info("clearing spec.tuning.writeTimeout after a failed run")
			setWriteTimeout(ctx, nil)
		}
	}, NodeTimeout(5*time.Minute))

	It("puts the value on every running pod without a restart", func(ctx SpecContext) {
		By("setting spec.tuning.writeTimeout to 60s")
		setWriteTimeout(ctx, &metav1.Duration{Duration: 60 * time.Second})

		By("reading olcWriteTimeout back from cn=config on every pod")
		Eventually(ctx, func() map[string][]string {
			return liveWriteTimeouts(ctx)
		}).WithTimeout(convergeBudget).WithPolling(5*time.Second).Should(
			And(HaveLen(len(allPods)), HaveEach(Equal([]string{"60"}))),
			"every pod, read-write and read-only, must carry olcWriteTimeout: 60 "+
				"without a restart (ADR-056 decision 5)")

		expectNoRestart(ctx, allPods, identities, revisions)

		By("asserting the directory still answers and takes a write")
		refreshLDAPConn()
		dn := addReplTestUser(ldapConn, "writetimeout-live", 44111)
		Expect(ldapExists(ldapConn, dn)).To(BeTrue())
		Expect(ldapConn.Del(ldap.NewDelRequest(dn, nil))).To(Succeed())
	}, NodeTimeout(10*time.Minute))

	It("takes the value off every running pod when the field is cleared", func(ctx SpecContext) {
		By("clearing spec.tuning.writeTimeout")
		setWriteTimeout(ctx, nil)

		By("asserting the attribute is gone from every pod")
		Eventually(ctx, func() map[string][]string {
			return liveWriteTimeouts(ctx)
		}).WithTimeout(convergeBudget).WithPolling(5*time.Second).Should(
			And(HaveLen(len(allPods)), HaveEach(BeEmpty())),
			"clearing the field must delete olcWriteTimeout on every pod without a restart")

		expectNoRestart(ctx, allPods, identities, revisions)
	}, NodeTimeout(10*time.Minute))
})

// setWriteTimeout sets or clears spec.tuning.writeTimeout on the fixture
// cluster. Get/Update with retry: the controller writes status on the same
// object, so a stale resourceVersion is normal.
func setWriteTimeout(ctx context.Context, d *metav1.Duration) {
	Eventually(ctx, func() error {
		sc := &ldapv1alpha1.SlapdCluster{}
		if err := crdClient.Get(ctx, nsName(namespace, "slapd"), sc); err != nil {
			return err
		}
		sc.Spec.Tuning.WriteTimeout = d
		return crdClient.Update(ctx, sc)
	}).WithTimeout(2*time.Minute).WithPolling(3*time.Second).Should(Succeed(),
		"setting spec.tuning.writeTimeout")
}

// liveWriteTimeouts reads olcWriteTimeout from the cn=config entry of every
// pod, read-write and read-only, keyed by pod name.
func liveWriteTimeouts(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	forEachPodConfigConn(ctx, func(pod string, conn *ldap.Conn) {
		res, err := conn.Search(ldap.NewSearchRequest(
			"cn=config", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
			0, 0, false, "(objectClass=*)", []string{"olcWriteTimeout"}, nil))
		Expect(err).NotTo(HaveOccurred(), "read cn=config on %s", pod)
		Expect(res.Entries).To(HaveLen(1), "cn=config on %s", pod)
		var values []string
		for _, v := range res.Entries[0].GetEqualFoldAttributeValues("olcWriteTimeout") {
			values = append(values, strings.TrimSpace(v))
		}
		out[pod] = values
	})
	Expect(out).NotTo(BeEmpty(), "no pod was read")
	return out
}

// writeTimeoutUnset reports slapd's default: the attribute absent, or the
// literal 0 a bootstrapped configuration carries.
func writeTimeoutUnset(live []string) bool {
	return len(live) == 0 || (len(live) == 1 && live[0] == "0")
}

// podIdentities records each pod's UID and its containers' restart counts, so
// a later comparison catches a replaced pod and a restarted container alike.
func podIdentities(ctx context.Context, pods []string) map[string]string {
	out := map[string]string{}
	for _, name := range pods {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "get pod %s", name)
		id := string(p.UID)
		for _, cs := range p.Status.ContainerStatuses {
			id += fmt.Sprintf(" %s=%d", cs.Name, cs.RestartCount)
		}
		out[name] = id
	}
	return out
}

// expectNoRestart asserts that no pod was replaced or restarted and no pod
// template changed since the identities and revisions were recorded.
func expectNoRestart(ctx context.Context, pods []string, identities, revisions map[string]string) {
	By("asserting no pod was replaced or restarted and no pod template changed")
	Expect(podIdentities(ctx, pods)).To(Equal(identities),
		"a live tunable must not replace or restart a pod")
	Expect(statefulSetRevisions(ctx)).To(Equal(revisions),
		"a live tunable must not change a pod template (ADR-013)")
}

// statefulSetRevisions is the update revision of both StatefulSets, the
// read-only one included when it exists. Unchanged revisions mean no pod
// template changed.
func statefulSetRevisions(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, name := range []string{"slapd", "slapd-readonly"} {
		s, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if name == "slapd-readonly" && apierrors.IsNotFound(err) {
			continue
		}
		Expect(err).NotTo(HaveOccurred(), "get statefulset %s", name)
		out[name] = s.Status.UpdateRevision
	}
	return out
}
