package e2e_test

// ADR-036 decision 5: SlapdForceWritable, the human's release of pods the
// authorship gate holds when no evidence can.
//
// The hold is made by a witness the operator cannot read: slapd-1 refuses all
// ingress, the operator's included, and slapd-0 is rebuilt from nothing, so
// its databases are created read-only and held for slapd-1. slapd-2 answers,
// and remembers what slapd-0 wrote before (at least the seed's and earlier
// specs' entries under slapd-0's serverID), so:
//
//  1. NoPriorHistory is refused as Contradicted, and releases nothing.
//  2. The spec is immutable.
//  3. AcceptHistoryLoss naming one database is honoured: that database is
//     released on slapd-0 with evidence recording slapd-1 as unanswered, and
//     the other database stays held.
//
// Then the cut goes and the other database is released by the gate itself.

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

var _ = Describe("SlapdForceWritable (ADR-036)",
	Label("resilience", "authorship-gate", "force-writable"), func() {

		It("refuses a contradicted NoPriorHistory and honours AcceptHistoryLoss for the named database only",
			func(ctx SpecContext) {
				if pods := rwPodNames(ctx, "slapd"); len(pods) < 3 {
					Skip(fmt.Sprintf("needs three RW pods (one rebuilt, one unreachable, one "+
						"remembering), have %d", len(pods)))
				}
				const (
					rebuilt     = "slapd-0"
					unreachable = "slapd-1"
					remembering = "slapd-2"
					cut         = "force-writable-cut"
				)
				named := databaseFor(ctx, Default, baseDN)
				var other string
				for _, sd := range clusterDatabases(ctx) {
					if sd.Name != named.Name {
						other = sd.Name
					}
				}
				Expect(other).NotTo(BeEmpty(), "the fixture needs a second database to show the scope")

				var requests []string
				DeferCleanup(func(ctx SpecContext) {
					deletePolicy(ctx, cut)
					setRole(ctx, unreachable, "")
					// The pod that admitted nothing missed the close of every
					// connection to the rebuilt pod; a restart drops what it may
					// still wait on, so the next spec does not inherit it.
					restartPod(ctx, unreachable)
					for _, name := range requests {
						_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdForceWritable{
							ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
					}
				})

				By("letting " + unreachable + " admit nothing at all, the operator included")
				setRole(ctx, unreachable, "x")
				applyPolicy(ctx, &networkingv1.NetworkPolicy{
					ObjectMeta: metav1.ObjectMeta{Name: cut, Namespace: namespace},
					Spec: networkingv1.NetworkPolicySpec{
						PodSelector: byRole("x"),
						PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
					},
				})

				By("waiting until the operator itself reports " + unreachable + " silent")
				// A label reaches a pod's identity late (over 15 s on one node of
				// the lab), and a rebuild evaluated before the cut bites is
				// released for good. PodsResponsive is the operator's own reading
				// of which read-write pods answered LDAP, from where the gate reads.
				Eventually(ctx, func(g Gomega) {
					sc := &ldapv1alpha1.SlapdCluster{}
					g.Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "slapd"}, sc)).To(Succeed())
					cond := meta.FindStatusCondition(sc.Status.Conditions, "PodsResponsive")
					g.Expect(cond).NotTo(BeNil())
					g.Expect(cond.Status).To(Equal(metav1.ConditionFalse), "condition: %+v", cond)
					g.Expect(cond.Message).To(ContainSubstring(unreachable), "condition: %+v", cond)
				}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
					"the operator kept reaching %s through the cut; the policy is not enforced "+
						"against it and this spec cannot build the hold it needs", unreachable)

				rebuildPod(ctx, rebuilt, []string{"config", "data", "accesslog"})

				By("waiting until " + rebuilt + " is held for " + unreachable + " in both databases")
				for _, db := range []string{named.Name, other} {
					Eventually(ctx, func(g Gomega) {
						hold := holdOf(ctx, g, db, rebuilt)
						g.Expect(hold).NotTo(BeNil(), "%s not held in %s", rebuilt, db)
						g.Expect(hold.Missing).To(ContainElement(unreachable), "hold: %+v", *hold)
					}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
						"the cut must make %s a missing witness; if it never does, the policy is not "+
							"enforced against the operator and this spec tests nothing", unreachable)
				}

				By("asserting NoPriorHistory, which " + remembering + " contradicts")
				genesis := forceWritable(ctx, "force-genesis", ldapv1alpha1.ForceWritableNoPriorHistory, nil)
				requests = append(requests, genesis)
				sfw := waitDecided(ctx, genesis)
				Expect(sfw.Status.Phase).To(Equal(ldapv1alpha1.ForceWritableRefused), "status: %+v", sfw.Status)
				Expect(sfw.Status.Reason).To(Equal("Contradicted"), "status: %+v", sfw.Status)
				Expect(sfw.Status.Message).To(ContainSubstring(remembering))
				Expect(sfw.Status.Evidence).NotTo(BeEmpty())
				for _, e := range sfw.Status.Evidence {
					Expect(e.Released).To(BeFalse(), "a refused request released %+v", e)
				}

				By("checking the refusal released nothing")
				for _, db := range []string{named.Name, other} {
					Expect(holdOf(ctx, Default, db, rebuilt)).NotTo(BeNil(),
						"%s was released in %s by a refused request", rebuilt, db)
				}

				By("checking the request cannot be edited into another one")
				sfw.Spec.Assertion = ldapv1alpha1.ForceWritableAcceptHistoryLoss
				Expect(crdClient.Update(ctx, sfw)).NotTo(Succeed(), "a SlapdForceWritable spec must be immutable")

				By("accepting the history loss for " + named.Name + " only")
				disaster := forceWritable(ctx, "force-disaster", ldapv1alpha1.ForceWritableAcceptHistoryLoss,
					[]string{named.Name})
				requests = append(requests, disaster)
				sfw = waitDecided(ctx, disaster)
				Expect(sfw.Status.Phase).To(Equal(ldapv1alpha1.ForceWritableHonoured), "status: %+v", sfw.Status)
				Expect(sfw.Status.Message).To(ContainSubstring(unreachable),
					"the decision must name the copy it could not read")

				var rec *ldapv1alpha1.ForceWritableEvidence
				for i := range sfw.Status.Evidence {
					e := &sfw.Status.Evidence[i]
					Expect(e.Database).To(Equal(named.Name), "evidence outside the named database: %+v", *e)
					if e.Pod == rebuilt {
						rec = e
					}
				}
				Expect(rec).NotTo(BeNil(), "no evidence for %s: %+v", rebuilt, sfw.Status.Evidence)
				Expect(rec.Released).To(BeTrue())
				Expect(rec.HoldReason).NotTo(BeEmpty())
				var sawUnreachable bool
				for _, r := range rec.Readings {
					if r.Witness == unreachable {
						sawUnreachable = true
						Expect(r.Answered).To(BeFalse(), "reading: %+v", r)
					}
				}
				Expect(sawUnreachable).To(BeTrue(), "the evidence must record %s, which did not answer: %+v",
					unreachable, rec.Readings)

				By("checking " + named.Name + " is released on " + rebuilt + " and " + other + " is not")
				Eventually(ctx, func(g Gomega) {
					g.Expect(holdOf(ctx, g, named.Name, rebuilt)).To(BeNil())
				}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
				Expect(holdOf(ctx, Default, other, rebuilt)).NotTo(BeNil(),
					"%s was released in %s, which the request did not name", rebuilt, other)

				By("removing the cut: the gate releases " + other + " itself")
				deletePolicy(ctx, cut)
				setRole(ctx, unreachable, "")
				Eventually(ctx, func(g Gomega) {
					g.Expect(holdOf(ctx, g, other, rebuilt)).To(BeNil())
				}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

				waitForCrossSiteReplication(ctx, "the SlapdForceWritable spec")
			}, NodeTimeout(25*time.Minute))
	})

// holdOf returns pod's hold in the SlapdDatabase named db, or nil.
func holdOf(ctx SpecContext, g Gomega, db, pod string) *ldapv1alpha1.AuthorshipHold {
	sd := &ldapv1alpha1.SlapdDatabase{}
	g.Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: db}, sd)).To(Succeed())
	for i := range sd.Status.AuthorshipHolds {
		if sd.Status.AuthorshipHolds[i].Pod == pod {
			return &sd.Status.AuthorshipHolds[i]
		}
	}
	return nil
}

func forceWritable(ctx SpecContext, prefix string, assertion ldapv1alpha1.ForceWritableAssertion, dbs []string) string {
	name := fmt.Sprintf("%s-%d", prefix, time.Now().Unix())
	Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdForceWritable{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: ldapv1alpha1.SlapdForceWritableSpec{
			ClusterRef: "slapd",
			Databases:  dbs,
			Assertion:  assertion,
			Reason:     "e2e: " + strings.ToLower(string(assertion)),
		},
	})).To(Succeed())
	return name
}

func waitDecided(ctx SpecContext, name string) *ldapv1alpha1.SlapdForceWritable {
	sfw := &ldapv1alpha1.SlapdForceWritable{}
	Eventually(ctx, func() ldapv1alpha1.ForceWritablePhase {
		Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, sfw)).To(Succeed())
		return sfw.Status.Phase
	}).WithTimeout(3*time.Minute).WithPolling(3*time.Second).Should(
		Or(Equal(ldapv1alpha1.ForceWritableHonoured), Equal(ldapv1alpha1.ForceWritableRefused)),
		"SlapdForceWritable %s was never decided", name)
	return sfw
}
