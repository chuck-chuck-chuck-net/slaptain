package e2e_test

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	ldap "github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Adding or removing a SlapdDatabase must reconfigure every pod WITHOUT
// changing the pod template — the same claim scale_topology_test.go makes for
// spec.replicas, for the last remaining pod-template roll trigger.
//
// Since ADR-056 decision 8, adding a replicated database restarts each
// read-write pod exactly once, one at a time, by deleting it: slapd cannot take
// the database's session log source live, and the init container sets it at the
// next start. That is a pod deletion, not a roll: the template, and so the
// StatefulSet revision, stays as it was, and read-only pods are not touched.
// Removing a database restarts nothing.
//
// slapd needs no restart to gain or lose a database: the operation is a live
// ldap-add against cn=config. The roll is purely our orchestration — the
// directory list rides as DATABASE_DIRS on the init container's env
// (slapdcluster_controller.go:962), so changing the set re-renders the pod
// template and the StatefulSet controller replaces every pod. ADR-013 accepted
// that in May 2026 because the alternatives cost a new RBAC verb, a permanent
// sidecar, or a 60 s async race; its 2026-09-28 amendment retires the
// acceptance, because ADR-018's co-located Job pattern — which did not exist
// when the options were costed — makes the mkdir nearly free.
//
// Two assertions, mirroring the scale spec, because either alone is weak:
//
//	no roll  — the StatefulSet's revision hash is unchanged and every
//	           pre-existing pod keeps its UID. A pod replaced and healthy again
//	           looks identical from every other angle.
//	live add — the database is registered in every pod's cn=config afterwards.
//	           "Nothing restarted" is only interesting if the work happened.
//
// The remove half is the cheaper win and lands first in practice: an orphaned
// directory is disk, not a defect, so a delete needs no filesystem work at all
// and only ever rolled because the env var moved.
//
// Ungated: it needs nothing beyond the standard fixture, and it deletes its own
// database before yielding.
var _ = Describe("database hot add", Label("database-hotadd"), Ordered, func() {
	const (
		hotDB = "hotadd-db"
		// Its OWN tree, not under the fixture's suffix: slapd refuses a
		// database whose suffix is already served by a preceding one, and a
		// subordinate naming context is served by its parent database (the
		// same trap cleanup_policy_test.go documents).
		hotSuffix = "dc=hotadd,dc=hotadd,dc=test"
		// Unique per ADR-031 decision 3; 1/2 are the fixtures', 3/4
		// cleanupPolicy's. A duplicate is refused at reconcile and withholds
		// the stanzas of BOTH databases, so this number is load-bearing.
		hotRIDSegment = int32(5)

		settle = 8 * time.Minute
	)

	var (
		survivors      []string
		uidBefore      map[string]string
		revisionBefore string
	)

	podUIDs := func(ctx SpecContext, pods []string) map[string]string {
		out := map[string]string{}
		for _, p := range pods {
			pod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, p, metav1.GetOptions{})
			Expect(err).NotTo(HaveOccurred(), "reading pod %s", p)
			out[p] = string(pod.UID)
		}
		return out
	}

	revision := func(ctx SpecContext) string {
		sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, "slapd", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		return sts.Status.UpdateRevision
	}

	// snapshot records what must survive the change under test.
	snapshot := func(ctx SpecContext) {
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed())

		replicas := sc.Spec.Replicas
		if replicas == 0 {
			replicas = 1
		}
		survivors = nil
		for i := int32(0); i < replicas; i++ {
			survivors = append(survivors, fmt.Sprintf("slapd-%d", i))
		}
		for i := int32(0); i < sc.Spec.ReadReplicas; i++ {
			survivors = append(survivors, fmt.Sprintf("slapd-readonly-%d", i))
		}

		uidBefore = podUIDs(ctx, survivors)
		revisionBefore = revision(ctx)
		Expect(revisionBefore).NotTo(BeEmpty())
	}

	// assertNoRoll is the whole point of the spec: the pod template did not
	// move, and nothing was replaced. Checked twice — once immediately, and
	// once after a pause, because the operator re-renders the StatefulSet on a
	// watch and the roll can lag the change that triggered it.
	assertNoRoll := func(ctx SpecContext, what string) {
		Expect(revision(ctx)).To(Equal(revisionBefore),
			"the StatefulSet revision changed: %s reached the pod template", what)
		Expect(podUIDs(ctx, survivors)).To(Equal(uidBefore),
			"a pod was replaced: %s must be a live cn=config operation", what)

		Consistently(ctx, func(g Gomega) {
			g.Expect(revision(ctx)).To(Equal(revisionBefore))
			g.Expect(podUIDs(ctx, survivors)).To(Equal(uidBefore))
		}).WithTimeout(45*time.Second).WithPolling(5*time.Second).Should(Succeed(),
			"the roll arrived late — %s still moves the pod template", what)
	}

	AfterAll(func(ctx SpecContext) {
		// Belt for a failed run; the remove spec deletes it on a green one.
		_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{
			ObjectMeta: metav1.ObjectMeta{Name: hotDB, Namespace: namespace},
		})
	})

	It("adds a database to every pod, restarting each read-write pod once so it takes the session log source", func(ctx SpecContext) {
		snapshot(ctx)
		var rwPods, roPods []string
		for _, p := range survivors {
			if strings.HasPrefix(p, "slapd-readonly-") {
				roPods = append(roPods, p)
			} else {
				rwPods = append(rwPods, p)
			}
		}

		By("creating the SlapdDatabase")
		createCleanupDB(ctx, hotDB, hotSuffix, ldapv1alpha1.CleanupPolicyDelete, true, hotRIDSegment)

		// Sampling starts at once: the restarts begin as soon as the database's
		// overlays exist on a pod, possibly before the CR reads Running.
		By("sampling the read-write pods until the database is Running and each pod has been replaced and is Ready again")
		seen := map[string]map[string]bool{}
		for _, name := range rwPods {
			seen[name] = map[string]bool{uidBefore[name]: true}
		}
		maxDown := 0
		Eventually(ctx, func(g Gomega) {
			down := 0
			replaced := 0
			for _, name := range rwPods {
				pod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
				if err != nil {
					down++
					continue
				}
				seen[name][string(pod.UID)] = true
				ready := pod.DeletionTimestamp == nil && podConditionReady(pod)
				if !ready {
					down++
				}
				if string(pod.UID) != uidBefore[name] && ready {
					replaced++
				}
			}
			maxDown = max(maxDown, down)
			g.Expect(slapdDatabaseRunning(crdClient, namespace, hotDB)).To(BeTrue(), "%s is not Running", hotDB)
			g.Expect(replaced).To(Equal(len(rwPods)),
				"every read-write pod must be restarted once and come back Ready")
		}).WithTimeout(2 * settle).WithPolling(2 * time.Second).Should(Succeed())
		Expect(maxDown).To(BeNumerically("<=", 1),
			"read-write pods must restart one at a time; %d were down together", maxDown)
		for _, name := range rwPods {
			Expect(seen[name]).To(HaveLen(2),
				"%s must have been restarted exactly once (UIDs seen: %v)", name, seen[name])
		}

		By("no further restart, no roll, read-only pods untouched")
		uidAfter := podUIDs(ctx, rwPods)
		Consistently(ctx, func(g Gomega) {
			g.Expect(podUIDs(ctx, rwPods)).To(Equal(uidAfter), "a read-write pod was restarted twice")
			g.Expect(revision(ctx)).To(Equal(revisionBefore), "the StatefulSet revision changed")
			for _, name := range roPods {
				g.Expect(podUIDs(ctx, []string{name})[name]).To(Equal(uidBefore[name]),
					"read-only pod %s was replaced; it carries no journal", name)
			}
		}).WithTimeout(90 * time.Second).WithPolling(5 * time.Second).Should(Succeed())

		By("the database is registered in every pod's cn=config")
		forEachPodConfigConn(ctx, func(pod string, conn *ldap.Conn) {
			Expect(configDBCount(conn, hotSuffix)).To(Equal(1),
				"pod %s does not serve %s", pod, hotSuffix)
		})

		By("every read-write pod sources the new database's session log from its journal")
		for _, pod := range rwPods {
			conn := dialPodConfigEventually(ctx, pod)
			db, ok := findMdb(observedMdbDatabases(conn), hotSuffix)
			Expect(ok).To(BeTrue(), "pod %s has no database %q", pod, hotSuffix)
			_, source := syncprovAttr(conn, db.dn, "olcSpSessionlogSource")
			_, inMemory := syncprovAttr(conn, db.dn, "olcSpSessionlog")
			conn.Close()
			Expect(source).To(HaveLen(1), "pod %s: %s has no session log source", pod, hotSuffix)
			Expect(strings.EqualFold(source[0], ldapv1alpha1.AccesslogSuffix(hotDB))).To(BeTrue(),
				"pod %s: source %q is not the database's own journal", pod, source[0])
			Expect(inMemory).To(BeEmpty(), "pod %s: an in-memory log beside the source", pod)
		}
	}, SpecTimeout(20*time.Minute))

	It("removes it from every pod without replacing one", func(ctx SpecContext) {
		snapshot(ctx)

		By("deleting the SlapdDatabase CR")
		Expect(crdClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{
			ObjectMeta: metav1.ObjectMeta{Name: hotDB, Namespace: namespace},
		})).To(Succeed())
		waitCRGone(ctx, hotDB)

		By("the database is gone from every pod's cn=config")
		forEachPodConfigConn(ctx, func(pod string, conn *ldap.Conn) {
			Expect(configDBCount(conn, hotSuffix)).To(Equal(0),
				"pod %s still serves %s", pod, hotSuffix)
		})

		assertNoRoll(ctx, "removing a SlapdDatabase")
	}, SpecTimeout(15*time.Minute))
})

// podConditionReady reports the pod's Ready condition; absent is not ready.
func podConditionReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
