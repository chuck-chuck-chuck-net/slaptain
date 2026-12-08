package e2e_test

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-055: the single writer endpoint. spec.singleWriter.enabled publishes
// <cluster>-write on exactly one read-write pod; the writer stays there while
// that pod is eligible, moves to the lowest eligible ordinal when it is not,
// and does not move back when the old pod returns.
//
// The container turns spec.singleWriter on, and spec.rotation off, for its
// duration and restores both. The authorship-gate skip is covered by the
// operator's envtest (singlewriter_envtest_test.go): building a hold here needs
// a PVC loss with replication lag, which the authorship specs already pay for.
var _ = Describe("ADR-055: a single writer endpoint",
	Label("single-writer"), Ordered, func() {

		const (
			cluster      = "slapd"
			writeSvcName = "slapd-write"
			// moveBudget pays for the pod's readiness to change and the
			// operator's pass that follows it. A deleted pod is terminating at
			// once; the budget is not a readiness-probe period.
			moveBudget = 90 * time.Second
		)

		var replicas int32

		writeSelector := func(ctx context.Context) string {
			svc, err := k8sClient.CoreV1().Services(namespace).Get(ctx, writeSvcName, metav1.GetOptions{})
			if err != nil {
				return "<" + err.Error() + ">"
			}
			if v, ok := svc.Spec.Selector["statefulset.kubernetes.io/pod-name"]; ok {
				return v
			}
			return "<fleet>"
		}
		condition := func(ctx context.Context) *metav1.Condition {
			sc := &ldapv1alpha1.SlapdCluster{}
			if err := crdClient.Get(ctx, nsName(namespace, cluster), sc); err != nil {
				return nil
			}
			return meta.FindStatusCondition(sc.Status.Conditions, "SingleWriterSelected")
		}
		describe := func(c *metav1.Condition) string {
			if c == nil {
				return "<no SingleWriterSelected>"
			}
			return fmt.Sprintf("%s/%s: %s", c.Status, c.Reason, c.Message)
		}
		update := func(ctx context.Context, mutate func(*ldapv1alpha1.SlapdCluster)) {
			Eventually(ctx, func() error {
				sc := &ldapv1alpha1.SlapdCluster{}
				if err := crdClient.Get(ctx, nsName(namespace, cluster), sc); err != nil {
					return err
				}
				mutate(sc)
				return crdClient.Update(ctx, sc)
			}).WithTimeout(30 * time.Second).Should(Succeed())
		}
		// readyEndpoints counts the ready addresses behind the write Service.
		readyEndpoints := func(ctx context.Context) int {
			slices, err := k8sClient.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
				LabelSelector: discoveryv1.LabelServiceName + "=" + writeSvcName,
			})
			if err != nil {
				return -1
			}
			n := 0
			seen := map[string]bool{}
			for _, s := range slices.Items {
				for _, e := range s.Endpoints {
					if e.Conditions.Ready != nil && *e.Conditions.Ready && e.TargetRef != nil && !seen[e.TargetRef.Name] {
						seen[e.TargetRef.Name] = true
						n++
					}
				}
			}
			return n
		}

		BeforeAll(func(ctx SpecContext) {
			sc := &ldapv1alpha1.SlapdCluster{}
			Expect(crdClient.Get(ctx, nsName(namespace, cluster), sc)).To(Succeed())
			replicas = max(sc.Spec.Replicas, 1)
			if replicas < 2 {
				Skip("a one-pod cluster has nowhere to move the writer to")
			}
			Eventually(ctx, rolloutSettled).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).
				Should(Succeed())

			originalSingle := sc.Spec.SingleWriter
			originalRotation := sc.Spec.Rotation
			DeferCleanup(func(ctx SpecContext) {
				By("restoring spec.singleWriter and spec.rotation")
				update(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
					sc.Spec.SingleWriter = originalSingle
					sc.Spec.Rotation = originalRotation
				})
				Eventually(ctx, rolloutSettled).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).
					Should(Succeed())
			})

			By("turning spec.singleWriter on, and spec.rotation off")
			on, off := true, false
			update(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
				sc.Spec.SingleWriter.Enabled = &on
				if sc.Spec.Rotation.Enabled != nil && *sc.Spec.Rotation.Enabled {
					sc.Spec.Rotation.Enabled = &off
				}
			})
		})

		It("selects exactly one pod, the lowest ordinal", func(ctx SpecContext) {
			Eventually(ctx, writeSelector).WithTimeout(moveBudget).WithPolling(time.Second).
				Should(Equal("slapd-0"))
			Eventually(ctx, readyEndpoints).WithTimeout(moveBudget).WithPolling(time.Second).
				Should(Equal(1), "the write Service must have exactly one ready endpoint")
			Eventually(ctx, func() string { return describe(condition(ctx)) }).
				WithTimeout(moveBudget).Should(HavePrefix("True/Selected: the write endpoint selects slapd-0"))
		})

		It("moves to the lowest eligible ordinal when the writer is deleted, and does not move back",
			func(ctx SpecContext) {
				Expect(writeSelector(ctx)).To(Equal("slapd-0"))
				t0 := time.Now()
				Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, "slapd-0", metav1.DeleteOptions{})).
					To(Succeed())

				By("recording the selector and condition while the writer moves")
				var moved time.Duration
				Eventually(ctx, func() string {
					sel := writeSelector(ctx)
					GinkgoWriter.Printf("t+%5.1fs selector=%s condition=%s\n",
						time.Since(t0).Seconds(), sel, describe(condition(ctx)))
					moved = time.Since(t0)
					return sel
				}).WithTimeout(moveBudget).WithPolling(time.Second).Should(Equal("slapd-1"),
					"the writer must move to the lowest eligible ordinal")
				AddReportEntry("single-writer move after deletion", moved.String())

				By("waiting for slapd-0 to come back Ready")
				Eventually(ctx, func() bool { return podReady(k8sClient, namespace, "slapd-0") }).
					WithTimeout(5 * time.Minute).WithPolling(2 * time.Second).Should(BeTrue())
				Eventually(ctx, rolloutSettled).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).
					Should(Succeed())

				By("checking that the returning pod does not get the writer back")
				Consistently(ctx, writeSelector).WithTimeout(30 * time.Second).WithPolling(2 * time.Second).
					Should(Equal("slapd-1"))
				Expect(describe(condition(ctx))).To(HavePrefix("True/Selected: the write endpoint selects slapd-1"))
				Expect(readyEndpoints(ctx)).To(Equal(1))
			})

		It("refuses a rotation that moves the endpoint, and leaves the selector where it is",
			func(ctx SpecContext) {
				before := writeSelector(ctx)
				Expect(before).To(HavePrefix("slapd-"))
				on := true
				update(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
					sc.Spec.Rotation.Enabled = &on
					sc.Spec.Rotation.Mode = ldapv1alpha1.RotationModeWriteOnly
					sc.Spec.Rotation.SlotLength = &metav1.Duration{Duration: 10 * time.Second}
					sc.Spec.Rotation.LeadTime = nil
					sc.Spec.Rotation.SlotsFromWriteToPurge = nil
				})
				DeferCleanup(func(ctx SpecContext) {
					off := false
					update(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
						sc.Spec.Rotation.Enabled = &off
						sc.Spec.Rotation.Mode = ""
						sc.Spec.Rotation.SlotLength = nil
					})
				})
				Eventually(ctx, func() string { return describe(condition(ctx)) }).
					WithTimeout(moveBudget).Should(HavePrefix("False/WriteEndpointDeclaredTwice"))
				// WriteOnly alone would move the endpoint every 10 s.
				Consistently(ctx, writeSelector).WithTimeout(35 * time.Second).WithPolling(time.Second).
					Should(Equal(before))
			})

		It("widens the endpoint to the fleet when turned off, rather than deleting it",
			func(ctx SpecContext) {
				update(ctx, func(sc *ldapv1alpha1.SlapdCluster) { sc.Spec.SingleWriter.Enabled = nil })
				Eventually(ctx, writeSelector).WithTimeout(moveBudget).WithPolling(time.Second).
					Should(Equal("<fleet>"))
				Eventually(ctx, func() *metav1.Condition { return condition(ctx) }).
					WithTimeout(moveBudget).Should(BeNil())
				Eventually(ctx, readyEndpoints).WithTimeout(moveBudget).WithPolling(time.Second).
					Should(Equal(int(replicas)))
			})
	})
