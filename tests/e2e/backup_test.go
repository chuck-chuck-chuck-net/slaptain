package e2e_test

import (
	"fmt"
	"os"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Backup e2e: exercises the SlapdBackup path (ADR-014, Phases 2–3) end-to-end
// against an in-cluster versitygw S3 server. Gated by E2E_BACKUP=1.
//
// Prerequisites (the e2e.sh E2E_BACKUP flow applies these):
//   - versitygw deployed in the test namespace (tests/resources/versitygw.yaml),
//     exposing Service "versitygw":7480 and a Secret "versitygw-creds" with
//     access-key-id / secret-access-key, bucket "slaptain-backups" pre-created.
//   - The standard "slapd" cluster + SlapdDatabase already Running (BeforeSuite).
//
// Restore (Phases 4–5) is verified separately — it needs a second cluster
// lifecycle and endpoint and is run as a focused, iterated scenario.
var _ = Describe("backup", Label("backup"), Ordered, func() {
	const (
		backupName = "e2e-backup"
		bucket     = "slaptain-backups"
		credSecret = "versitygw-creds"
	)
	// Fully-qualified so it resolves from any namespace (the backup Job runs in
	// the workload namespace; the operator's inline S3 ops run in the operator's).
	endpoint := "http://versitygw." + namespace + ".svc:7480"

	BeforeAll(func(ctx SpecContext) {
		if os.Getenv("E2E_BACKUP") != "1" {
			Skip("E2E_BACKUP not set; skipping backup tests")
		}
		By("waiting for the versitygw S3 server to be ready")
		Eventually(ctx, func() bool {
			return deploymentReady(k8sClient, namespace, "versitygw")
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(BeTrue(),
			"versitygw Deployment not ready — apply tests/resources/versitygw.yaml")
	})

	AfterAll(func(ctx SpecContext) {
		if os.Getenv("E2E_BACKUP") != "1" {
			return
		}
		// Delete the SlapdBackup; its Job is garbage-collected via the owner ref.
		_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdBackup{
			ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: namespace},
		})
	})

	It("completes an on-demand backup to S3", func(ctx SpecContext) {
		By("creating a SlapdBackup pointing at versitygw")
		sb := &ldapv1alpha1.SlapdBackup{
			ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: namespace},
			Spec: ldapv1alpha1.SlapdBackupSpec{
				DatabaseRef: dbCRName,
				Storage: ldapv1alpha1.S3StorageSpec{
					Bucket:                bucket,
					Endpoint:              endpoint,
					Region:                "us-east-1",
					CredentialsSecretName: credSecret,
				},
			},
		}
		Expect(crdClient.Create(ctx, sb)).To(Succeed())

		By("waiting for the backup to reach phase Completed")
		var got ldapv1alpha1.SlapdBackup
		Eventually(ctx, func() ldapv1alpha1.SlapdBackupPhase {
			if err := crdClient.Get(ctx, client.ObjectKey{Name: backupName, Namespace: namespace}, &got); err != nil {
				return ""
			}
			return got.Status.Phase
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Equal(ldapv1alpha1.BackupPhaseCompleted),
			"backup did not complete; check the %s-backup Job logs", backupName)

		By("asserting the backup is a set: parts within partSize (default 1Gi) and a manifest written last (ADR-014 amendment 2026-12-14)")
		Expect(got.Status.Path).NotTo(BeEmpty(), "status.path should be the set's manifest key")
		Expect(got.Status.SizeBytes).To(BeNumerically(">", 0), "status.sizeBytes should be the uploaded artifact size")
		m := assertBackupSet(ctx, bucket, &got, 1<<30)
		Expect(m.Parts).To(HaveLen(1), "a dump that fits in one part is a one-part set")

		By("asserting the backup recorded WHERE it read from (ADR-014 amendment 2026-09-12)")
		// A backup is one pod's view of the DIT. Which pod, and whether that pod
		// was current with its peers, is recorded unconditionally — on every
		// topology, replicated or not. The contextCSN vector is asserted only in
		// restore_replay_test.go, which is gated on a replicated cluster: an
		// unreplicated database has no syncprov overlay and therefore no
		// contextCSN to record.
		Expect(got.Status.SourcePod).To(Equal("slapd-0"),
			"status.sourcePod should name the pod the artifact was read from")
		// Both source conditions are recorded unconditionally, and the trigger is
		// their own absence rather than the backup Job's (ADR-026 R3): keying it
		// on the Job made one lost status write lose the record forever, observed
		// 2026-09-15 as a Completed backup with a nil SourceConverged condition.
		conv := findCondition(got.Status.Conditions, "SourceConverged")
		Expect(conv).NotTo(BeNil(),
			"a backup must always carry a SourceConverged condition, whatever it says")
		Expect(conv.Reason).NotTo(BeEmpty())
		suffixHealthy := findCondition(got.Status.Conditions, "SourceSuffixHealthy")
		Expect(suffixHealthy).NotTo(BeNil(),
			"a backup must always carry a SourceSuffixHealthy condition (ADR-025), whatever it says")
		Expect(suffixHealthy.Reason).NotTo(BeEmpty())
		fmt.Fprintf(GinkgoWriter, "backup source: pod=%s contextCSN=%v SourceConverged=%s (%s: %s) SourceSuffixHealthy=%s (%s)\n",
			got.Status.SourcePod, got.Status.SourceContextCSN, conv.Status, conv.Reason, conv.Message,
			suffixHealthy.Status, suffixHealthy.Reason)
	})

	// ADR-014 amendment 2026-12-14, decisions 3 and 6: retention deletes an
	// expired set whole, and it does so in a prune Job, never from the
	// operator pod. Two backups a minute apart under maxCount 1: the older
	// one goes, record and set, and a prune Job named for it ran.
	It("prunes an expired backup set in a Job", func(ctx SpecContext) {
		const schedule = "e2e-retention"
		var (
			mu        sync.Mutex
			pruneJobs = map[string]bool{} // Job name -> succeeded
		)
		w, err := k8sClient.BatchV1().Jobs(namespace).Watch(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/component=backup-prune",
		})
		Expect(err).NotTo(HaveOccurred())
		defer w.Stop()
		go func() {
			defer GinkgoRecover()
			for ev := range w.ResultChan() {
				if job, ok := ev.Object.(*batchv1.Job); ok {
					mu.Lock()
					pruneJobs[job.Name] = pruneJobs[job.Name] || job.Status.Succeeded > 0
					mu.Unlock()
				}
			}
		}()

		By("scheduling a backup every minute, the first at once, keeping one")
		Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdScheduledBackup{
			ObjectMeta: metav1.ObjectMeta{Name: schedule, Namespace: namespace},
			Spec: ldapv1alpha1.SlapdScheduledBackupSpec{
				DatabaseRef: dbCRName,
				Schedule:    "* * * * *",
				Immediate:   true,
				Retention:   ldapv1alpha1.ScheduledBackupRetention{MaxCount: 1},
				Storage: ldapv1alpha1.S3StorageSpec{
					Bucket: bucket, Endpoint: endpoint, Region: "us-east-1",
					CredentialsSecretName: credSecret,
				},
			},
		})).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdScheduledBackup{
				ObjectMeta: metav1.ObjectMeta{Name: schedule, Namespace: namespace}})
		})

		// The first tick can follow the immediate backup within seconds, and
		// the older backup is then pruned at once: every completed backup seen
		// is recorded, and the oldest of them is the one that must go.
		By("waiting for two completed backups and the older one to be pruned, record and set")
		seen := map[string]ldapv1alpha1.SlapdBackup{}
		var oldest, newest ldapv1alpha1.SlapdBackup
		Eventually(ctx, func(g Gomega) {
			var list ldapv1alpha1.SlapdBackupList
			g.Expect(crdClient.List(ctx, &list, client.InNamespace(namespace),
				client.MatchingLabels{"ldap.chuck-chuck-chuck.net/scheduled-backup": schedule})).To(Succeed())
			for _, b := range list.Items {
				if b.Status.Phase == ldapv1alpha1.BackupPhaseCompleted && b.Status.Path != "" {
					seen[b.Name] = b
				}
			}
			g.Expect(len(seen)).To(BeNumerically(">=", 2), "completed backups seen: %d", len(seen))
			oldest, newest = ldapv1alpha1.SlapdBackup{}, ldapv1alpha1.SlapdBackup{}
			for _, b := range seen {
				if oldest.Name == "" || b.CreationTimestamp.Before(&oldest.CreationTimestamp) {
					oldest = b
				}
				if newest.Name == "" || newest.CreationTimestamp.Before(&b.CreationTimestamp) {
					newest = b
				}
			}
			err := crdClient.Get(ctx, client.ObjectKey{Name: oldest.Name, Namespace: namespace}, &ldapv1alpha1.SlapdBackup{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%s is still there (%v)", oldest.Name, err)
		}).WithTimeout(4 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

		// The kept set's manifest is where setDir says, so the pruned set's
		// absence below is not a wrong path.
		code, out := versitygwShell(ctx, fmt.Sprintf(`test -f %q/manifest.json`, setDir(bucket, newest.Status.Path)))
		Expect(code).To(BeZero(), "the kept backup %s's set is not in the bucket:\n%s", newest.Name, out)
		dir := setDir(bucket, oldest.Status.Path)
		// The store may keep an emptied prefix as a directory; no object
		// may be left in it.
		code, out = versitygwShell(ctx, fmt.Sprintf(
			`[ ! -d %q ] || [ -z "$(find %q -type f)" ] || { ls -laR %q; exit 1; }`, dir, dir, dir))
		Expect(code).To(BeZero(), "the pruned backup %s's set is still in the bucket:\n%s", oldest.Name, out)

		By("verifying a prune Job deleted it")
		mu.Lock()
		defer mu.Unlock()
		Expect(pruneJobs).To(HaveKeyWithValue(oldest.Name+"-prune", true),
			"no prune Job for %s succeeded; seen: %v", oldest.Name, pruneJobs)
	})

	// ADR-014 amendment 2026-12-14, decisions 4 and 5: the storage's
	// ServiceAccount, pod labels and annotations reach the Job's pod, an
	// explicit addressing reaches the upload step, and the step logs the
	// principal it obtained. The pod is found by the user's label alone, so
	// finding it at all proves the label arrived.
	It("runs the backup Job under the storage's identity and logs its principal", func(ctx SpecContext) {
		const (
			name       = "e2e-backup-identity"
			sa         = "e2e-backup-identity"
			labelKey   = "e2e.example/backup-identity"
			annotation = "e2e.example/note"
		)
		_, err := k8sClient.CoreV1().ServiceAccounts(namespace).Create(ctx,
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: sa, Namespace: namespace}}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdBackup{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
			_ = k8sClient.CoreV1().ServiceAccounts(namespace).Delete(ctx, sa, metav1.DeleteOptions{})
		})

		// The operator reaps the Job, and its pod, once the backup completes:
		// the pod is read, and its upload log fetched, as it goes by.
		var (
			mu     sync.Mutex
			seen   *corev1.Pod
			logOut string
			logErr error
		)
		w, err := k8sClient.CoreV1().Pods(namespace).Watch(ctx, metav1.ListOptions{LabelSelector: labelKey + "=on"})
		Expect(err).NotTo(HaveOccurred())
		defer w.Stop()
		go func() {
			defer GinkgoRecover()
			for ev := range w.ResultChan() {
				pod, ok := ev.Object.(*corev1.Pod)
				if !ok {
					continue
				}
				for _, cs := range pod.Status.ContainerStatuses {
					if cs.Name != "upload" || cs.State.Terminated == nil {
						continue
					}
					raw, err := k8sClient.CoreV1().Pods(namespace).GetLogs(pod.Name,
						&corev1.PodLogOptions{Container: "upload"}).DoRaw(ctx)
					mu.Lock()
					if seen == nil {
						seen, logOut, logErr = pod.DeepCopy(), string(raw), err
					}
					mu.Unlock()
				}
			}
		}()

		By("backing up with a ServiceAccount, a pod label, a pod annotation and explicit path addressing")
		Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdBackup{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec: ldapv1alpha1.SlapdBackupSpec{
				DatabaseRef: dbCRName,
				Storage: ldapv1alpha1.S3StorageSpec{
					Bucket: bucket, Endpoint: endpoint, Region: "us-east-1",
					CredentialsSecretName: credSecret,
					ServiceAccountName:    sa,
					PodLabels:             map[string]string{labelKey: "on"},
					PodAnnotations:        map[string]string{annotation: "identity"},
					Addressing:            "path",
				},
			},
		})).To(Succeed())
		var got ldapv1alpha1.SlapdBackup
		Eventually(ctx, func() ldapv1alpha1.SlapdBackupPhase {
			if err := crdClient.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, &got); err != nil {
				return ""
			}
			return got.Status.Phase
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Equal(ldapv1alpha1.BackupPhaseCompleted),
			"backup did not complete; check the %s-backup Job", name)
		assertBackupSet(ctx, bucket, &got, 1<<30)

		By("asserting the Job's pod ran under the identity and logged its principal")
		mu.Lock()
		defer mu.Unlock()
		Expect(seen).NotTo(BeNil(), "no pod with %s=on and a terminated upload container was seen", labelKey)
		Expect(seen.Spec.ServiceAccountName).To(Equal(sa))
		Expect(seen.Annotations).To(HaveKeyWithValue(annotation, "identity"))
		Expect(seen.Labels).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "slaptain"))
		Expect(logErr).NotTo(HaveOccurred())
		Expect(logOut).To(MatchRegexp(`credentials: source=secret accessKeyID=\S{1,4}… expires=never`))
		fmt.Fprintf(GinkgoWriter, "backup Job pod %s: serviceAccount=%s\nupload log:\n%s\n",
			seen.Name, seen.Spec.ServiceAccountName, logOut)
	})
})
