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

// spec.tuning.writeTimeout, end to end (ADR-034 amendment 2026-12-06).
//
// olcWriteTimeout cannot be changed on a running slapd: the modify hangs the
// process. Read from slapd.d at startup it is in force from the first
// connection. So it travels the startup-only route: the operator publishes a
// record into <cluster>-startup-config, the init container sets it offline at
// pod start, and the change lands at a restart the operator does not take.
//
// What this pins, in the order a user meets it:
//
//  1. setting the field publishes `olcWriteTimeout<TAB>cn=config<TAB>60`,
//     changes no pod template, leaves every running slapd without the value,
//     and the SlapdCluster reports StartupConfigConverged=False/
//     RestartRequired naming every pod, read-write and read-only;
//  2. after a restart every pod carries olcWriteTimeout: 60 and the condition
//     is True;
//  3. clearing the field removes the record, the running pods keep 60 and are
//     reported, and one restart later the attribute is gone.
//
// Ungated. It restarts the whole fleet twice, one pod at a time, and leaves the
// field as it found it. Run it alone with E2E_LABEL_FILTER=write-timeout.
var _ = Describe("spec.tuning.writeTimeout is startup-only", Label("write-timeout"), Ordered, func() {

	const (
		configMapName = "slapd-startup-config"
		record        = "olcWriteTimeout\tcn=config\t60"
		restartBudget = 8 * time.Minute
	)

	var (
		allPods []string
		orig    *metav1.Duration
	)

	BeforeAll(func(ctx SpecContext) {
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed())
		orig = sc.Spec.Tuning.WriteTimeout
		if orig != nil {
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
	}, NodeTimeout(15*time.Minute))

	AfterAll(func(ctx SpecContext) {
		// Belt for a failed run; a green one cleared the field in its last
		// spec. Non-asserting, so a failure reports its own cause.
		sc := &ldapv1alpha1.SlapdCluster{}
		if err := crdClient.Get(ctx, nsName(namespace, "slapd"), sc); err != nil {
			return
		}
		if sc.Spec.Tuning.WriteTimeout == nil {
			return
		}
		GinkgoLogr.Info("clearing spec.tuning.writeTimeout after a failed run")
		setWriteTimeout(ctx, nil)
		awaitStartupTable(ctx, configMapName, func(lines []string) bool {
			return !containsWriteTimeoutRecord(lines)
		}, 3*time.Minute)
		restartRWFleet(ctx, allPods, restartBudget)
	}, NodeTimeout(30*time.Minute))

	It("publishes the record and leaves every running pod alone", func(ctx SpecContext) {
		revisions := statefulSetRevisions(ctx)

		By("setting spec.tuning.writeTimeout to 60s")
		setWriteTimeout(ctx, &metav1.Duration{Duration: 60 * time.Second})

		By("waiting for the record in " + configMapName)
		Eventually(ctx, func() []string {
			return startupConfigLines(ctx, configMapName)
		}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(ContainElement(record),
			"the table must carry the server-global record, three tab-separated fields "+
				"with cn=config as the second (ADR-034)")

		By("asserting the SlapdCluster reports that a restart is required")
		Eventually(ctx, func() string {
			return describeClusterStartupConditionAtGeneration(ctx)
		}).WithTimeout(5*time.Minute).WithPolling(10*time.Second).Should(
			HavePrefix("False/RestartRequired"),
			"the operator must report the declared write timeout as not yet in force")
		cond := clusterStartupConfigCondition(ctx)
		Expect(cond).NotTo(BeNil())
		for _, pod := range allPods {
			Expect(cond.Message).To(ContainSubstring(pod+" ("),
				"the condition must name every pod that needs the restart, read-only ones "+
					"included; got: %s", cond.Message)
		}

		By("asserting no running slapd was given the value")
		for pod, live := range liveWriteTimeouts(ctx) {
			Expect(writeTimeoutUnset(live)).To(BeTrue(),
				"%s carries olcWriteTimeout %v before any restart: the operator must never "+
					"write this attribute to a running slapd (ADR-034 R2)", pod, live)
		}

		By("asserting no pod template changed")
		Expect(statefulSetRevisions(ctx)).To(Equal(revisions),
			"setting the field must not roll a pod (ADR-013)")
	}, NodeTimeout(15*time.Minute))

	It("puts the value in force when the pods restart", func(ctx SpecContext) {
		restartRWFleet(ctx, allPods, restartBudget)
		waitClusterSettled(ctx)

		By("reading olcWriteTimeout back from cn=config on every pod")
		for pod, live := range liveWriteTimeouts(ctx) {
			Expect(live).To(Equal([]string{"60"}),
				"%s must carry olcWriteTimeout: 60 after its restart", pod)
		}

		By("asserting the condition has gone True")
		Eventually(ctx, func() string {
			return describeCondition(clusterStartupConfigCondition(ctx))
		}).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(HavePrefix("True/Converged"))

		By("asserting the directory still answers and takes a write")
		refreshLDAPConn()
		dn := addReplTestUser(ldapConn, "writetimeout-after-restart", 44111)
		Expect(ldapExists(ldapConn, dn)).To(BeTrue())
		Expect(ldapConn.Del(ldap.NewDelRequest(dn, nil))).To(Succeed())
	}, NodeTimeout(30*time.Minute))

	It("returns to slapd's default when the field is cleared and the pods restart", func(ctx SpecContext) {
		By("clearing spec.tuning.writeTimeout")
		setWriteTimeout(ctx, nil)

		By("waiting for the record to leave the table, the key still present")
		Eventually(ctx, func() (bool, error) {
			cm, err := k8sClient.CoreV1().ConfigMaps(namespace).Get(ctx, configMapName, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			text, present := cm.Data["startup-config"]
			return present && !strings.Contains(text, "olcWriteTimeout"), nil
		}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
			"clearing the field must remove the record and keep the key: an absent key "+
				"means unmanaged and would leave the value on disk")

		By("asserting the running pods keep 60 and are reported")
		Eventually(ctx, func() string {
			return describeClusterStartupConditionAtGeneration(ctx)
		}).WithTimeout(5*time.Minute).WithPolling(10*time.Second).Should(
			HavePrefix("False/RestartRequired"),
			"a pod still running the old value differs from what is declared")
		for pod, live := range liveWriteTimeouts(ctx) {
			Expect(live).To(Equal([]string{"60"}),
				"%s must keep olcWriteTimeout: 60 until it restarts", pod)
		}

		restartRWFleet(ctx, allPods, restartBudget)
		waitClusterSettled(ctx)

		By("asserting the attribute is gone from every pod")
		for pod, live := range liveWriteTimeouts(ctx) {
			Expect(writeTimeoutUnset(live)).To(BeTrue(),
				"%s still carries olcWriteTimeout %v after the field was cleared and the pod "+
					"restarted", pod, live)
		}

		By("asserting the condition is True for a cluster that declares nothing")
		Eventually(ctx, func() string {
			return describeCondition(clusterStartupConfigCondition(ctx))
		}).WithTimeout(5 * time.Minute).WithPolling(10 * time.Second).Should(
			HavePrefix("True/NoStartupOnlyAttributes"))
	}, NodeTimeout(30*time.Minute))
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
		out[pod] = res.Entries[0].GetEqualFoldAttributeValues("olcWriteTimeout")
	})
	Expect(out).NotTo(BeEmpty(), "no pod was read")
	return out
}

// writeTimeoutUnset reports slapd's default: the attribute absent, or the
// literal 0 a bootstrapped configuration carries.
func writeTimeoutUnset(live []string) bool {
	return len(live) == 0 || (len(live) == 1 && strings.TrimSpace(live[0]) == "0")
}

func containsWriteTimeoutRecord(lines []string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, "olcWriteTimeout\t") {
			return true
		}
	}
	return false
}

// clusterStartupConfigCondition returns the SlapdCluster's
// StartupConfigConverged condition, or nil.
func clusterStartupConfigCondition(ctx context.Context) *metav1.Condition {
	sc := &ldapv1alpha1.SlapdCluster{}
	if err := crdClient.Get(ctx, nsName(namespace, "slapd"), sc); err != nil {
		return nil
	}
	return findCondition(sc.Status.Conditions, "StartupConfigConverged")
}

// describeClusterStartupConditionAtGeneration renders the condition only once
// it was computed from the cluster's current generation, so a verdict left over
// from before a spec edit cannot satisfy a wait.
func describeClusterStartupConditionAtGeneration(ctx context.Context) string {
	sc := &ldapv1alpha1.SlapdCluster{}
	if err := crdClient.Get(ctx, nsName(namespace, "slapd"), sc); err != nil {
		return "<unreadable>"
	}
	cond := findCondition(sc.Status.Conditions, "StartupConfigConverged")
	if cond == nil {
		return "<absent>"
	}
	if cond.ObservedGeneration != sc.Generation {
		return fmt.Sprintf("<stale: observedGeneration %d, generation %d> %s",
			cond.ObservedGeneration, sc.Generation, describeCondition(cond))
	}
	return describeCondition(cond)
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
