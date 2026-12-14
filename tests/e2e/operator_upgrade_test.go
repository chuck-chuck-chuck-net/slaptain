package e2e_test

import (
	"fmt"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-059: an operator upgrade restarts no slapd pod.
//
// With spec.images unset, the operator resolves a cluster's images once, when
// it writes the first StatefulSet, and from then on keeps what that StatefulSet
// runs. Before ADR-059 the images followed the operator's default tag, so every
// `helm upgrade` of the operator rewrote every defaulted pod template and the
// StatefulSet controller rolled every slapd pod.
//
// The upgrade here is the cheapest faithful one: the operator's default
// data-plane tag (OPERATOR_IMAGE_TAG on its Deployment) moves to a tag that is
// not in any registry, and the operator pod is replaced. An operator that
// followed it would roll the pods onto an image that cannot be pulled, which
// the pod UIDs and the StatefulSets' revisions show at once. The operator's
// own image does not change, so the binary under test is the one before and
// after; the data-plane epoch therefore stays where it was, which is the case
// the ADR says must roll nothing.
//
// Four claims, in order:
//
//	no roll     — after the upgrade and a reconcile the new operator was seen
//	              to finish, every slapd pod (RW and RO) keeps its UID, and
//	              both StatefulSets keep their images, generation, update
//	              revision and both ADR-059 annotations.
//	Jobs follow — a mkdir Job created after the upgrade (a database added)
//	              runs the slapd-init image the cluster runs, not the new
//	              default.
//	edit        — a spec.images.select edit resolves fresh: both StatefulSets
//	              move to the operator's CURRENT default tag, with the
//	              selector's suffix. Only the StatefulSet spec is asserted;
//	              that tag does not exist, so the pods are never waited on.
//	restore     — the operator gets its original default tag back, whatever
//	              happened above (AfterAll).
//
// Ungated: it needs nothing beyond the standard fixture, and it deletes its own
// cluster. It does replace the operator pod twice; the fixture pins its images
// by tag, so the fixture is not affected by the moved default.
var _ = Describe("operator upgrade", Label("operator-upgrade", "adr-059"), Ordered, func() {
	const (
		cluster = "slapd-upgrade"
		roSTS   = cluster + "-readonly"
		db1     = "upgrade-db"
		db2     = "upgrade-db-late"
		suffix1 = "dc=upgrade,dc=test"
		suffix2 = "dc=upgradelate,dc=test"

		// A tag that no registry holds. An operator that resolved a pod
		// template from it produced a pod that cannot start.
		absentTag = "e2e-adr059-absent"

		annEpoch = "ldap.chuck-chuck-chuck.net/data-plane-epoch"
		annInput = "ldap.chuck-chuck-chuck.net/images-input"

		settle = 8 * time.Minute
	)
	pods := []string{cluster + "-0", cluster + "-1", roSTS + "-0"}

	type stsRecord struct {
		Slapd, Init    string
		Generation     int64
		UpdateRevision string
		Epoch, Input   string
	}
	var (
		origTag     string // the operator's default tag before the upgrade; "" until it was moved
		uidBefore   map[string]string
		stsBefore   map[string]stsRecord
		clusterInit string
	)

	readSTS := func(ctx SpecContext, name string) stsRecord {
		sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "read StatefulSet %s", name)
		rec := stsRecord{
			Generation:     sts.Generation,
			UpdateRevision: sts.Status.UpdateRevision,
			Epoch:          sts.Annotations[annEpoch],
			Input:          sts.Annotations[annInput],
		}
		for _, c := range sts.Spec.Template.Spec.Containers {
			if c.Name == "slapd" {
				rec.Slapd = c.Image
			}
		}
		for _, c := range sts.Spec.Template.Spec.InitContainers {
			if c.Name == "init" {
				rec.Init = c.Image
			}
		}
		return rec
	}
	readBoth := func(ctx SpecContext) map[string]stsRecord {
		return map[string]stsRecord{cluster: readSTS(ctx, cluster), roSTS: readSTS(ctx, roSTS)}
	}
	podUIDs := func(ctx SpecContext) map[string]string {
		out := map[string]string{}
		for _, p := range pods {
			pod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, p, metav1.GetOptions{})
			Expect(err).NotTo(HaveOccurred(), "read pod %s", p)
			out[p] = string(pod.UID)
		}
		return out
	}
	updateCluster := func(ctx SpecContext, mutate func(*ldapv1alpha1.SlapdCluster)) {
		Eventually(ctx, func() error {
			sc := &ldapv1alpha1.SlapdCluster{}
			if err := crdClient.Get(ctx, nsName(namespace, cluster), sc); err != nil {
				return err
			}
			mutate(sc)
			return crdClient.Update(ctx, sc)
		}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed())
	}
	// reconciledByCurrentOperator waits until the operator has observed the
	// cluster's current generation. status.observedGeneration is written after
	// both StatefulSets were applied in the same pass, so it is evidence the
	// running operator re-rendered them, not that something did once.
	reconciledByCurrentOperator := func(ctx SpecContext) {
		Eventually(ctx, func() bool {
			sc := &ldapv1alpha1.SlapdCluster{}
			if err := crdClient.Get(ctx, nsName(namespace, cluster), sc); err != nil {
				return false
			}
			return sc.Status.ObservedGeneration == sc.Generation
		}).WithTimeout(5*time.Minute).WithPolling(3*time.Second).Should(BeTrue(),
			"the operator never observed %s's current generation", cluster)
	}

	BeforeAll(func(ctx SpecContext) {
		src := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), src)).To(Succeed())

		dep := operatorDeployment(ctx)
		tag := operatorEnv(dep, "OPERATOR_IMAGE_TAG")
		Expect(tag).NotTo(BeEmpty(), "the operator Deployment sets no OPERATOR_IMAGE_TAG")
		Expect(tag).NotTo(Equal(absentTag), "the operator already runs on the absent tag; a previous run did not restore it")

		DeferCleanup(func(ctx SpecContext) {
			By("deleting " + cluster + ", its databases and its PVCs")
			for _, db := range []string{db2, db1} {
				_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{ObjectMeta: metav1.ObjectMeta{Name: db, Namespace: namespace}})
			}
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdCluster{ObjectMeta: metav1.ObjectMeta{Name: cluster, Namespace: namespace}})
			Eventually(ctx, func() bool {
				err := crdClient.Get(ctx, nsName(namespace, cluster), &ldapv1alpha1.SlapdCluster{})
				return apierrors.IsNotFound(err)
			}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(BeTrue(), "%s was not removed", cluster)
			for _, pvc := range []string{
				"config-" + cluster + "-0", "data-" + cluster + "-0", "accesslog-" + cluster + "-0",
				"config-" + cluster + "-1", "data-" + cluster + "-1", "accesslog-" + cluster + "-1",
				"config-" + roSTS + "-0", "data-" + roSTS + "-0",
			} {
				_ = k8sClient.CoreV1().PersistentVolumeClaims(namespace).Delete(ctx, pvc, metav1.DeleteOptions{})
			}
		})

		// Two RW pods, as the fixture runs: a database added to a one-pod
		// replicated cluster takes a different accesslog path (no accesslog
		// volume), which is not what this spec is about.
		By("creating a defaulted cluster (spec.images unset) with two RW pods and one RO pod")
		enabled := true
		Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdCluster{
			ObjectMeta: metav1.ObjectMeta{Name: cluster, Namespace: namespace},
			Spec: ldapv1alpha1.SlapdClusterSpec{
				ImagePullSecrets: src.Spec.ImagePullSecrets,
				Replicas:         2,
				ReadReplicas:     1,
				Replication:      ldapv1alpha1.SlapdReplicationConfig{Enabled: true},
				LDAP:             ldapv1alpha1.SlapdLDAPConfig{TLS: ldapv1alpha1.SlapdTLSConfig{Enabled: false}},
				Persistence: ldapv1alpha1.SlapdPersistenceConfig{
					Config:    ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
					Data:      ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
					Accesslog: ldapv1alpha1.SlapdPVCConfig{Size: "1Gi"},
				},
			},
		})).To(Succeed())
		createUpgradeDB(ctx, cluster, db1, suffix1, 1, &enabled)

		By("waiting for both fleets to be ready and the database Running")
		Eventually(ctx, func() bool {
			return statefulSetReady(k8sClient, namespace, cluster) && statefulSetReady(k8sClient, namespace, roSTS)
		}).WithTimeout(settle).WithPolling(5*time.Second).Should(BeTrue(), "%s never became ready", cluster)
		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, db1)
		}).WithTimeout(settle).WithPolling(5*time.Second).Should(BeTrue(), "%s never reached Running", db1)
	})

	AfterAll(func(ctx SpecContext) {
		if origTag == "" {
			return
		}
		By("restoring the operator's default tag to " + origTag)
		setOperatorDefaultTag(ctx, origTag)
		waitOperatorRolledOut(ctx, origTag)
	})

	It("records the cluster's defaulted images at the operator's default tag", func(ctx SpecContext) {
		tag := operatorEnv(operatorDeployment(ctx), "OPERATOR_IMAGE_TAG")
		stsBefore = readBoth(ctx)
		uidBefore = podUIDs(ctx)
		for name, rec := range stsBefore {
			Expect(tagOf(rec.Slapd)).To(Equal(tag), "%s's slapd image %q is not at the operator's default tag", name, rec.Slapd)
			Expect(tagOf(rec.Init)).To(Equal(tag), "%s's init image %q is not at the operator's default tag", name, rec.Init)
			Expect(rec.UpdateRevision).NotTo(BeEmpty(), "%s has no update revision", name)
		}
		rw := stsBefore[cluster]
		Expect(rw.Epoch).NotTo(BeEmpty(), "the RW StatefulSet carries no %s annotation", annEpoch)
		Expect(rw.Input).To(Equal("select=lmdb1.0/pure,slapd=,init="),
			"the RW StatefulSet's %s annotation", annInput)
		clusterInit = rw.Init
		GinkgoWriter.Printf("before the upgrade: pods %v\nStatefulSets %+v\n", uidBefore, stsBefore)
	})

	It("restarts no slapd pod when the operator's default tag moves", func(ctx SpecContext) {
		dep := operatorDeployment(ctx)
		origTag = operatorEnv(dep, "OPERATOR_IMAGE_TAG")

		By("upgrading the operator: default data-plane tag " + origTag + " -> " + absentTag)
		setOperatorDefaultTag(ctx, absentTag)
		waitOperatorRolledOut(ctx, absentTag)

		By("making the new operator reconcile the cluster: a generation bump it must observe")
		updateCluster(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
			sc.Spec.Tuning.WriteTimeout = &metav1.Duration{Duration: 60 * time.Second}
		})
		reconciledByCurrentOperator(ctx)

		By("nothing rolled: pod UIDs, images, update revisions and annotations as before")
		check := func(g Gomega) {
			after := readBoth(ctx)
			for name, b := range stsBefore {
				a := after[name]
				g.Expect(a.Slapd).To(Equal(b.Slapd), "%s's slapd image moved with the operator's default", name)
				g.Expect(a.Init).To(Equal(b.Init), "%s's init image moved with the operator's default", name)
				g.Expect(a.UpdateRevision).To(Equal(b.UpdateRevision), "%s's pod template changed", name)
				g.Expect(a.Epoch).To(Equal(b.Epoch), "%s's %s", name, annEpoch)
				g.Expect(a.Input).To(Equal(b.Input), "%s's %s", name, annInput)
			}
			// The spec edit above bumped the SlapdCluster, not the
			// StatefulSets: an unchanged generation is an unchanged spec.
			g.Expect(after[cluster].Generation).To(Equal(stsBefore[cluster].Generation), "the RW StatefulSet's spec changed")
			g.Expect(after[roSTS].Generation).To(Equal(stsBefore[roSTS].Generation), "the RO StatefulSet's spec changed")
			g.Expect(podUIDs(ctx)).To(Equal(uidBefore), "a slapd pod was replaced by the operator upgrade")
		}
		check(Default)
		Consistently(ctx, check).WithTimeout(60*time.Second).WithPolling(5*time.Second).Should(Succeed(),
			"the roll arrived late")
		GinkgoWriter.Printf("after the upgrade: pods %v\nStatefulSets %+v\n", podUIDs(ctx), readBoth(ctx))
	})

	It("runs a Job created after the upgrade on the cluster's images", func(ctx SpecContext) {
		var (
			mu     sync.Mutex
			images = map[string]string{} // Job name -> mkdir image
		)
		w, err := k8sClient.BatchV1().Jobs(namespace).Watch(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/instance=" + cluster + ",app.kubernetes.io/component=database-dirs",
		})
		Expect(err).NotTo(HaveOccurred())
		defer w.Stop()
		go func() {
			defer GinkgoRecover()
			for ev := range w.ResultChan() {
				if ev.Type != watch.Added && ev.Type != watch.Modified {
					continue
				}
				job, ok := ev.Object.(*batchv1.Job)
				if !ok {
					continue
				}
				for _, c := range job.Spec.Template.Spec.Containers {
					mu.Lock()
					images[job.Name] = c.Image
					mu.Unlock()
				}
			}
		}()

		By("adding a database: the mkdir Job is built by the upgraded operator")
		enabled := true
		createUpgradeDB(ctx, cluster, db2, suffix2, 2, &enabled)

		seen := func() map[string]string {
			mu.Lock()
			defer mu.Unlock()
			out := make(map[string]string, len(images))
			for k, v := range images {
				out[k] = v
			}
			return out
		}
		Eventually(ctx, func() int { return len(seen()) }).WithTimeout(3*time.Minute).WithPolling(time.Second).
			Should(BeNumerically(">=", 1), "no mkdir Job for %s appeared", db2)
		for job, img := range seen() {
			Expect(img).To(Equal(clusterInit),
				"mkdir Job %s runs %q; the cluster runs %q, and the operator's default is now %q", job, img, clusterInit, absentTag)
		}

		By("the database reaches Running, so the Job's image also worked")
		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, db2)
		}).WithTimeout(settle).WithPolling(5*time.Second).Should(BeTrue(), "%s never reached Running", db2)
		for job, img := range seen() {
			Expect(img).To(Equal(clusterInit), "mkdir Job %s runs %q", job, img)
		}
		GinkgoWriter.Printf("mkdir Jobs after the upgrade: %v\n", seen())
		Expect(podUIDs(ctx)).To(Equal(uidBefore), "adding a database replaced a pod")
	})

	It("resolves the images fresh when the user edits spec.images.select", func(ctx SpecContext) {
		By("asking for the patched flavour")
		updateCluster(ctx, func(sc *ldapv1alpha1.SlapdCluster) {
			sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{Flavour: "slaptain"}
		})

		// Both StatefulSets move to the operator's CURRENT default tag. It is
		// not in any registry, so the pods are not waited on: the pod template
		// is the decision under test.
		Eventually(ctx, func(g Gomega) {
			for name, rec := range readBoth(ctx) {
				g.Expect(tagOf(rec.Slapd)).To(HavePrefix(absentTag+"-"), "%s's slapd image", name)
				g.Expect(tagOf(rec.Slapd)).To(HaveSuffix("-slaptain"), "%s's slapd image", name)
				g.Expect(tagOf(rec.Init)).To(Equal(tagOf(rec.Slapd)), "%s's init image must follow slapd's", name)
			}
			g.Expect(readSTS(ctx, cluster).Input).To(Equal("select=lmdb1.0/slaptain,slapd=,init="),
				"the RW StatefulSet's %s annotation", annInput)
		}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
			"a select edit must resolve the images at the operator's current default tag")
		GinkgoWriter.Printf("after the select edit: StatefulSets %+v\n", readBoth(ctx))
	})
})

// createUpgradeDB declares a replicated database on the named cluster.
func createUpgradeDB(ctx SpecContext, cluster, name, suffix string, ridSegment int32, replicated *bool) {
	dc := strings.TrimPrefix(strings.SplitN(suffix, ",", 2)[0], "dc=")
	Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdDatabase{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: ldapv1alpha1.SlapdDatabaseSpec{
			ClusterRef:  cluster,
			Suffix:      suffix,
			Replication: ldapv1alpha1.DatabaseReplicationConfig{Enabled: replicated, RIDSegment: &ridSegment},
			Seed: &ldapv1alpha1.DatabaseSeedConfig{
				Entries: []string{fmt.Sprintf(
					"dn: %s\nobjectClass: top\nobjectClass: dcObject\nobjectClass: organization\no: %s\ndc: %s",
					suffix, dc, dc)},
			},
		},
	})).To(Succeed(), "create SlapdDatabase %s", name)
}

// operatorDeployment returns the operator's Deployment.
func operatorDeployment(ctx SpecContext) *appsv1.Deployment {
	deps, err := k8sClient.AppsV1().Deployments(operatorNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "control-plane=controller-manager",
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(deps.Items).To(HaveLen(1),
		"exactly one operator Deployment (control-plane=controller-manager) expected in %s", operatorNamespace)
	return &deps.Items[0]
}

// operatorEnv returns the value of an env var on the operator's manager container.
func operatorEnv(dep *appsv1.Deployment, key string) string {
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name != "manager" {
			continue
		}
		for _, e := range c.Env {
			if e.Name == key {
				return e.Value
			}
		}
	}
	return ""
}

// setOperatorDefaultTag sets OPERATOR_IMAGE_TAG — the tag the operator defaults
// spec.images to — on the operator's Deployment, which replaces its pod.
func setOperatorDefaultTag(ctx SpecContext, tag string) {
	Eventually(ctx, func() error {
		dep := operatorDeployment(ctx)
		found := false
		for i := range dep.Spec.Template.Spec.Containers {
			c := &dep.Spec.Template.Spec.Containers[i]
			if c.Name != "manager" {
				continue
			}
			for j := range c.Env {
				if c.Env[j].Name == "OPERATOR_IMAGE_TAG" {
					c.Env[j].Value = tag
					found = true
				}
			}
		}
		if !found {
			return fmt.Errorf("the operator's manager container has no OPERATOR_IMAGE_TAG")
		}
		_, err := k8sClient.AppsV1().Deployments(operatorNamespace).Update(ctx, dep, metav1.UpdateOptions{})
		return err
	}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed())
}

// waitOperatorRolledOut waits until the operator Deployment runs exactly one
// pod, Ready and not terminating, whose manager container carries tag.
func waitOperatorRolledOut(ctx SpecContext, tag string) {
	Eventually(ctx, func(g Gomega) {
		dep := operatorDeployment(ctx)
		g.Expect(dep.Status.ObservedGeneration).To(BeNumerically(">=", dep.Generation))
		pods, err := k8sClient.CoreV1().Pods(operatorNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: metav1.FormatLabelSelector(dep.Spec.Selector),
		})
		g.Expect(err).NotTo(HaveOccurred())
		var live []corev1.Pod
		for _, p := range pods.Items {
			if p.DeletionTimestamp == nil {
				live = append(live, p)
			}
		}
		g.Expect(pods.Items).To(HaveLen(1), "old operator pods still present")
		g.Expect(live).To(HaveLen(1))
		p := live[0]
		var env string
		for _, c := range p.Spec.Containers {
			for _, e := range c.Env {
				if c.Name == "manager" && e.Name == "OPERATOR_IMAGE_TAG" {
					env = e.Value
				}
			}
		}
		g.Expect(env).To(Equal(tag), "the running operator pod's default tag")
		g.Expect(podReady(k8sClient, operatorNamespace, p.Name)).To(BeTrue(), "operator pod %s not Ready", p.Name)
	}).WithTimeout(5*time.Minute).WithPolling(3*time.Second).Should(Succeed(),
		"the operator did not roll out with default tag %s", tag)
}
