package e2e_test

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// A cluster records that it formed, and no condition outlives its evidence
// (ADR-061, #122).
//
// A one-pod replicated cluster of its own, with one replicated database. Once
// its pod is Ready it has formed: status.formedAt is set, the phase is
// Running, PodsResponsive is True, and ReplicationConverged settles on
// Unknown/TooFewPods (one pod: nothing to compare). Then its slapd image is
// pinned to a tag no registry holds, so the replacement pod cannot start. A
// cluster that formed and has no Ready pod is Degraded, not Bootstrapping;
// formedAt keeps its value; PodsResponsive, with no pod to read, is not True.
// Restoring the images and deleting the stuck pod (#45's recovery: an
// OrderedReady StatefulSet does not replace a pod that never became Ready)
// brings it back to Running with the same formedAt.
//
// Ungated: one single-pod cluster of its own, created and deleted here. The
// steps are Ordered and ContinueOnFailure, so a run that fails step 1 still
// reports what step 2 sees; steps 2 and 3 skip only when step 1 never got the
// pod Ready, which leaves nothing to observe.
var _ = Describe("formation record: a formed cluster with no Ready pod is Degraded",
	Label("formation"), Ordered, ContinueOnFailure, func() {
		const (
			fmCluster = "slapd-formation"
			fmPod     = fmCluster + "-0"
			fmDB      = "formation-db"
			fmSuffix  = "dc=formation,dc=test"
			// Segments are scoped per cluster (ADR-031); 3 also stays clear of
			// the fixture's 1 and 2.
			fmRIDSegment = int32(3)

			// A tag that no registry holds: the pod made from it cannot start.
			absentTag = "e2e-formation-absent"

			// The startup probe's budget (ADR-030: 300 s) bounds how long a
			// pod may take to become Ready.
			podReadyBudget = 5 * time.Minute
			// The status follows the StatefulSet within a few reconcile
			// passes; the suite's usual budget for a status transition.
			statusBudget = 3 * time.Minute
			// The roll that takes the pod down: the operator's template
			// write, the old pod's termination grace (30 s default) and the
			// ADR-030 readiness budget (60 s), with margin.
			rollBudget = 3 * time.Minute
		)

		var (
			srcImages      ldapv1alpha1.SlapdImages
			srcPullSecrets []corev1.LocalObjectReference

			step1PodReady bool
			formedAt1     string
		)

		getCluster := func(ctx SpecContext, g Gomega) *ldapv1alpha1.SlapdCluster {
			sc := &ldapv1alpha1.SlapdCluster{}
			g.Expect(crdClient.Get(ctx, nsName(namespace, fmCluster), sc)).To(Succeed())
			return sc
		}

		// readFormedAt reads status.formedAt through an unstructured Get, not
		// the typed status. The e2e package imports operator/api/v1alpha1, and
		// on a tree without #122 that type has no FormedAt field; reading it
		// typed would not compile there, and this spec has to run red against
		// exactly that operator. The raw value is compared as written
		// (RFC 3339), which is what "unchanged" means for a record.
		readFormedAt := func(ctx SpecContext, g Gomega) (string, bool) {
			u := &unstructured.Unstructured{}
			u.SetGroupVersionKind(ldapv1alpha1.GroupVersion.WithKind("SlapdCluster"))
			g.Expect(crdClient.Get(ctx, nsName(namespace, fmCluster), u)).To(Succeed())
			v, found, err := unstructured.NestedString(u.Object, "status", "formedAt")
			g.Expect(err).NotTo(HaveOccurred(), "status.formedAt is not a string")
			return v, found && v != ""
		}

		describeCond := func(c *metav1.Condition) string {
			if c == nil {
				return "absent"
			}
			return fmt.Sprintf("%s/%s (%q)", c.Status, c.Reason, c.Message)
		}

		setImages := func(ctx SpecContext, mutate func(*ldapv1alpha1.SlapdImages)) {
			Eventually(ctx, func() error {
				sc := &ldapv1alpha1.SlapdCluster{}
				if err := crdClient.Get(ctx, nsName(namespace, fmCluster), sc); err != nil {
					return err
				}
				mutate(&sc.Spec.Images)
				return crdClient.Update(ctx, sc)
			}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed())
		}

		// templateSlapdImage is the slapd image the operator wrote into the
		// RW pod template.
		templateSlapdImage := func(ctx SpecContext, g Gomega) string {
			sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, fmCluster, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred(), "read %s's StatefulSet", fmCluster)
			for _, c := range sts.Spec.Template.Spec.Containers {
				if c.Name == "slapd" {
					return c.Image
				}
			}
			return ""
		}

		BeforeAll(func(ctx SpecContext) {
			src := &ldapv1alpha1.SlapdCluster{}
			Expect(crdClient.Get(ctx, client.ObjectKey{Name: "slapd", Namespace: namespace}, src)).To(Succeed())
			srcImages = *src.Spec.Images.DeepCopy()
			srcPullSecrets = src.Spec.ImagePullSecrets
		})

		AfterAll(func(ctx SpecContext) {
			By("deleting " + fmDB + ", " + fmCluster + " and its PVCs")
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{
				ObjectMeta: metav1.ObjectMeta{Name: fmDB, Namespace: namespace}})
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdCluster{
				ObjectMeta: metav1.ObjectMeta{Name: fmCluster, Namespace: namespace}})
			Eventually(ctx, func() bool {
				err := crdClient.Get(ctx, nsName(namespace, fmCluster), &ldapv1alpha1.SlapdCluster{})
				return apierrors.IsNotFound(err)
			}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(BeTrue(), "%s was not removed", fmCluster)
			// The operator generates the database's credentials Secret; a
			// later run must not adopt this run's.
			_ = k8sClient.CoreV1().Secrets(namespace).Delete(ctx, fmDB+"-credentials", metav1.DeleteOptions{})
			deleteRestorePVCs(ctx, fmCluster)
		})

		It("forms: Running, formedAt set, PodsResponsive=True, ReplicationConverged=Unknown/TooFewPods",
			func(ctx SpecContext) {
				By("creating a one-pod replicated cluster with one replicated database")
				enabled, delta := true, true
				ridSegment := fmRIDSegment
				Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdCluster{
					ObjectMeta: metav1.ObjectMeta{Name: fmCluster, Namespace: namespace},
					Spec: ldapv1alpha1.SlapdClusterSpec{
						Images:           *srcImages.DeepCopy(),
						ImagePullSecrets: srcPullSecrets,
						Replicas:         1,
						Replication:      ldapv1alpha1.SlapdReplicationConfig{Enabled: true},
						LDAP:             ldapv1alpha1.SlapdLDAPConfig{TLS: ldapv1alpha1.SlapdTLSConfig{Enabled: false}},
						Persistence: ldapv1alpha1.SlapdPersistenceConfig{
							Config:    ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
							Data:      ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
							Accesslog: ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
						},
					},
				})).To(Succeed())
				dc := strings.TrimPrefix(strings.SplitN(fmSuffix, ",", 2)[0], "dc=")
				Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdDatabase{
					ObjectMeta: metav1.ObjectMeta{Name: fmDB, Namespace: namespace},
					Spec: ldapv1alpha1.SlapdDatabaseSpec{
						ClusterRef: fmCluster,
						Suffix:     fmSuffix,
						Replication: ldapv1alpha1.DatabaseReplicationConfig{
							Enabled: &enabled, DeltaSync: &delta, RIDSegment: &ridSegment,
						},
						Seed: &ldapv1alpha1.DatabaseSeedConfig{
							Entries: []string{fmt.Sprintf(
								"dn: %s\nobjectClass: top\nobjectClass: dcObject\nobjectClass: organization\no: %s\ndc: %s",
								fmSuffix, dc, dc)},
						},
					},
				})).To(Succeed())

				By("waiting for the pod to become Ready")
				Eventually(ctx, func() bool { return podReady(k8sClient, namespace, fmPod) }).
					WithTimeout(podReadyBudget).WithPolling(5*time.Second).Should(BeTrue(),
					"%s never became Ready", fmPod)
				step1PodReady = true

				By("waiting for the database to reach Running")
				Eventually(ctx, func() bool { return slapdDatabaseRunning(crdClient, namespace, fmDB) }).
					WithTimeout(podReadyBudget).WithPolling(5*time.Second).Should(BeTrue(),
					"%s never reached Running", fmDB)

				By("reading Running, formedAt set and PodsResponsive=True")
				// Every expectation is collected before asserting, so a red run
				// names everything it saw, not only the first miss.
				Eventually(ctx, func(g Gomega) {
					sc := getCluster(ctx, g)
					fa, set := readFormedAt(ctx, g)
					pr := findCondition(sc.Status.Conditions, "PodsResponsive")
					var problems []string
					if sc.Status.Phase != ldapv1alpha1.PhaseRunning {
						problems = append(problems, fmt.Sprintf("phase %q, want Running", sc.Status.Phase))
					}
					if !set {
						problems = append(problems, "status.formedAt absent, want it set once the one pod is Ready")
					} else {
						formedAt1 = fa
					}
					if pr == nil || pr.Status != metav1.ConditionTrue {
						problems = append(problems, "PodsResponsive "+describeCond(pr)+", want True")
					}
					g.Expect(problems).To(BeEmpty(), "a formed one-pod replicated cluster")
				}).WithTimeout(statusBudget).WithPolling(5 * time.Second).Should(Succeed())

				By("waiting for ReplicationConverged to settle on Unknown/TooFewPods")
				// Not one read: right after Running the database is not yet
				// applied, the first readings fail, and the condition passes
				// through Unknown/CSNQueriesIncomplete first.
				Eventually(ctx, func(g Gomega) {
					rc := findCondition(getCluster(ctx, g).Status.Conditions, "ReplicationConverged")
					g.Expect(rc != nil && rc.Status == metav1.ConditionUnknown && rc.Reason == "TooFewPods").
						To(BeTrue(), "ReplicationConverged %s, want Unknown/TooFewPods", describeCond(rc))
				}).WithTimeout(statusBudget).WithPolling(5 * time.Second).Should(Succeed())
			})

		It("is Degraded, not Bootstrapping, when its one pod cannot start, and keeps formedAt",
			func(ctx SpecContext) {
				if !step1PodReady {
					Skip("step 1 never got " + fmPod + " Ready: there is no formed cluster to observe")
				}

				By("pinning spec.images.slapd.tag to " + absentTag + ", repository and init image as they are")
				setImages(ctx, func(im *ldapv1alpha1.SlapdImages) { im.Slapd.Tag = absentTag })

				By("waiting for the pod to be replaced by one on the absent tag")
				Eventually(ctx, func(g Gomega) {
					g.Expect(tagOf(templateSlapdImage(ctx, g))).To(Equal(absentTag),
						"the pod template never took the pinned tag (ADR-059: a tag pins and resolves from spec)")
					pod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, fmPod, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred(), "read %s", fmPod)
					var img string
					for _, c := range pod.Spec.Containers {
						if c.Name == "slapd" {
							img = c.Image
						}
					}
					g.Expect(tagOf(img)).To(Equal(absentTag), "%s still runs %q", fmPod, img)
				}).WithTimeout(rollBudget).WithPolling(5 * time.Second).Should(Succeed())

				By("reading Degraded, formedAt unchanged, PodsResponsive not True, the pod not Ready")
				Eventually(ctx, func(g Gomega) {
					sc := getCluster(ctx, g)
					fa, set := readFormedAt(ctx, g)
					pr := findCondition(sc.Status.Conditions, "PodsResponsive")
					var problems []string
					if podReady(k8sClient, namespace, fmPod) {
						problems = append(problems, fmPod+" is Ready on a tag no registry holds")
					}
					if sc.Status.Phase != ldapv1alpha1.PhaseDegraded {
						problems = append(problems, fmt.Sprintf(
							"phase %q, want Degraded: the cluster formed and has no Ready pod", sc.Status.Phase))
					}
					switch {
					case !set:
						problems = append(problems, "status.formedAt absent, want the value step 1 read")
					case formedAt1 == "":
						problems = append(problems, fmt.Sprintf(
							"status.formedAt %q now, but step 1 read none: nothing to compare", fa))
					case fa != formedAt1:
						problems = append(problems, fmt.Sprintf(
							"status.formedAt %q, want step 1's %q: the record moved", fa, formedAt1))
					}
					// Absent is not "not True": with no pod to read, the
					// operator says so (Unknown), it does not stay silent.
					if pr == nil || pr.Status == metav1.ConditionTrue {
						problems = append(problems, "PodsResponsive "+describeCond(pr)+", want present and not True")
					}
					g.Expect(problems).To(BeEmpty(), "a formed cluster whose one pod cannot start")
				}).WithTimeout(statusBudget).WithPolling(5 * time.Second).Should(Succeed())
			})

		It("returns to Running with the same formedAt once the images are restored and the pod deleted",
			func(ctx SpecContext) {
				if !step1PodReady {
					Skip("step 1 never got " + fmPod + " Ready: there is no formed cluster to observe")
				}

				By("restoring the images the cluster was created with")
				setImages(ctx, func(im *ldapv1alpha1.SlapdImages) { *im = *srcImages.DeepCopy() })
				Eventually(ctx, func(g Gomega) {
					g.Expect(tagOf(templateSlapdImage(ctx, g))).NotTo(Equal(absentTag),
						"the pod template still carries the absent tag")
				}).WithTimeout(rollBudget).WithPolling(5 * time.Second).Should(Succeed())

				By("deleting the stuck pod: an OrderedReady StatefulSet does not replace it by itself (#45)")
				err := k8sClient.CoreV1().Pods(namespace).Delete(ctx, fmPod, metav1.DeleteOptions{})
				Expect(client.IgnoreNotFound(err)).To(Succeed(), "delete %s", fmPod)

				Eventually(ctx, func() bool { return podReady(k8sClient, namespace, fmPod) }).
					WithTimeout(podReadyBudget).WithPolling(5*time.Second).Should(BeTrue(),
					"%s never became Ready on the restored images", fmPod)

				By("reading Running and the formedAt step 1 read")
				Eventually(ctx, func(g Gomega) {
					sc := getCluster(ctx, g)
					fa, set := readFormedAt(ctx, g)
					var problems []string
					if sc.Status.Phase != ldapv1alpha1.PhaseRunning {
						problems = append(problems, fmt.Sprintf("phase %q, want Running", sc.Status.Phase))
					}
					switch {
					case !set:
						problems = append(problems, "status.formedAt absent, want the value step 1 read")
					case formedAt1 == "":
						problems = append(problems, fmt.Sprintf(
							"status.formedAt %q now, but step 1 read none: nothing to compare", fa))
					case fa != formedAt1:
						problems = append(problems, fmt.Sprintf(
							"status.formedAt %q, want step 1's %q: a recovery re-stamped the record", fa, formedAt1))
					}
					g.Expect(problems).To(BeEmpty(), "a formed cluster back on its images")
				}).WithTimeout(statusBudget).WithPolling(5 * time.Second).Should(Succeed())
			})
	})
