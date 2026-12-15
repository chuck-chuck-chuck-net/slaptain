/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/suffixprobe"
)

const backupFieldManager = "slapdbackup-controller"

// SlapdBackupReconciler reconciles a SlapdBackup object. It runs an on-demand
// backup of one SlapdDatabase's data tree to S3 by creating a co-located Job
// (slapcat → gzip → upload). See ADR-014.
type SlapdBackupReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// DefaultImageTag resolves the slapd-init image tag when unpinned, mirroring
	// the SlapdCluster controller.
	DefaultImageTag string
	// OperatorImage is the operator's own image reference (repository:tag), used
	// for the Job's uploader container. Wired from the OPERATOR_IMAGE env.
	OperatorImage string
	// ClusterDomain is the cluster's DNS domain, used to build the per-pod FQDN
	// for the source contextCSN read (ADR-015). Optional: when unset it is
	// resolved on demand, so an unwired manager still records honest sources.
	ClusterDomain string
	// SiteName is which site of a mesh this operator runs at, from its own
	// installation config (SITE_NAME) rather than from any CR — the same value
	// the SlapdCluster and SlapdDatabase controllers carry. Needed because the
	// mesh derivation is in-memory only, so this controller must resolve
	// spec.meshRef itself (ADR-028 §4, MESH-PLAN Phase 6a). Empty means "no
	// mesh features", and a cluster without spec.meshRef never consults it.
	SiteName string
}

// clusterDomain returns the configured DNS domain, resolving it on demand when
// the manager did not wire one (ADR-015 precedence: CLUSTER_DOMAIN env →
// resolv.conf → cluster.local). Called only when a backup Job is created, so
// the lazy resolution costs nothing on the hot path.
func (r *SlapdBackupReconciler) clusterDomain() string {
	if r.ClusterDomain != "" {
		return r.ClusterDomain
	}
	return ResolveClusterDomain()
}

// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdbackups,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdbackups/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapddatabases;slapdclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete

func (r *SlapdBackupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	sb := &ldapv1alpha1.SlapdBackup{}
	if err := r.Get(ctx, req.NamespacedName, sb); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Backups are immutable once finished — nothing more to do except release the
	// Job's hold on the slapd PVCs.
	//
	// ADR-018: the finished Job's pod keeps `kubernetes.io/pvc-protection` on
	// pod-0's config/data/accesslog PVCs for as long as the pod object exists, so
	// a retained backup record would block ADR-012 case-2 recovery on pod-0
	// indefinitely. Reaping from this early return is deliberate (R3): the
	// terminal phase is already persisted and this branch precedes Job creation,
	// so the reap can never re-trigger a backup. It is idempotent, so repeating
	// it on every reconcile of a finished backup is harmless (ADR-001).
	if sb.Status.Phase == ldapv1alpha1.BackupPhaseCompleted || sb.Status.Phase == ldapv1alpha1.BackupPhaseFailed {
		if sb.Status.JobName != "" {
			if err := reapJob(ctx, r.Client, sb.Namespace, sb.Status.JobName); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Resolve the database (same namespace) and its cluster.
	sd := &ldapv1alpha1.SlapdDatabase{}
	if err := r.Get(ctx, client.ObjectKey{Name: sb.Spec.DatabaseRef, Namespace: sb.Namespace}, sd); err != nil {
		if apierrors.IsNotFound(err) {
			r.setPending(ctx, sb, "DatabaseNotFound", fmt.Sprintf("SlapdDatabase %q not found", sb.Spec.DatabaseRef))
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	sc := &ldapv1alpha1.SlapdCluster{}
	if err := r.Get(ctx, client.ObjectKey{Name: sd.Spec.ClusterRef, Namespace: sb.Namespace}, sc); err != nil {
		if apierrors.IsNotFound(err) {
			r.setPending(ctx, sb, "ClusterNotFound", fmt.Sprintf("SlapdCluster %q not found", sd.Spec.ClusterRef))
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}
	// Resolve spec.meshRef, exactly as the SlapdCluster and SlapdDatabase
	// controllers do straight after their own Get. The derivation is applied
	// in memory and never written back (ADR-028 §4), so every consumer of the
	// derived fields has to resolve for itself — MESH-PLAN Phase 4's landed
	// note, and this is the third consumer (Phase 6a).
	//
	// Two things downstream read those fields, and both were wrong here:
	//
	//   - isReplicationParticipant, which decides whether this backup may
	//     claim SourceConverged=True/NotReplicated;
	//   - SlapdCluster.NeedsAccesslogVolume, which decides whether the backup
	//     Job mounts /accesslog. slapcat loads the whole cn=config and
	//     validates every olcDbDirectory, the accesslog DB's included, so a
	//     single-replica mesh member's backup Job was built without the mount
	//     its own cn=config requires.
	//
	// A failure here does NOT fail the backup. A backup always takes a backup
	// (ADR-014 amendment) and this resolution only sharpens the circumstances
	// it records, so an unreadable mesh is logged and the pass continues on
	// the unresolved spec — where isReplicationParticipant still answers
	// honestly, because it checks spec.meshRef in its own right.
	if err := resolveMeshWiring(ctx, r.Client, sc, r.SiteName); err != nil {
		logf.FromContext(ctx).Info("mesh resolution failed; recording backup circumstances from the unresolved spec",
			"cluster", sc.Name, "meshRef", sc.Spec.MeshRef, "err", err)
	}

	if sc.Status.Phase != ldapv1alpha1.PhaseRunning {
		r.setPending(ctx, sb, "ClusterNotReady", fmt.Sprintf("SlapdCluster %q is %s, waiting for Running", sc.Name, sc.Status.Phase))
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	if r.OperatorImage == "" {
		// Deploy misconfiguration — won't self-heal, but surface it loudly and
		// keep checking in case the Deployment is fixed.
		r.setPending(ctx, sb, "OperatorImageUnset", "operator image not configured (OPERATOR_IMAGE env); cannot run backup Job")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// The key is fixed when the Job is created and recorded with it, so a
	// backup Job an older operator started (one object, no manifest) is
	// finished under the key it is writing.
	objectKey := sb.Status.Path
	if objectKey == "" {
		objectKey = backupManifestKey(sb, sc, sd)
	}

	// Where the artifact comes from is a static fact about how backups work
	// (the Job co-locates with pod-0), so it is recorded on every pass, not only
	// the one that creates the Job — an operator restart between Create and the
	// status patch must not leave the record blank.
	sb.Status.SourcePod = backupSourcePod(sc)

	jobName := sb.Name + "-backup"
	job := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKey{Name: jobName, Namespace: sb.Namespace}, job)
	if err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	jobExists := err == nil

	// Record the circumstances the artifact is taken under: which pod it comes
	// from, where that pod sat in the replication timeline, and what the cluster
	// said about convergence and about its suffix entry. This is honesty, not
	// policy — nothing here can refuse or delay the backup (ADR-014 amendment
	// 2026-09-12).
	//
	// The trigger is the record's own absence, never the Job's (ADR-026 R3) —
	// see shouldRecordSourceCircumstances. jobExists is passed on only to caveat
	// what the recorded CSN vector means: a lower bound when recorded before the
	// dump, the source's later position when recorded after it.
	if shouldRecordSourceCircumstances(sb.Status) {
		r.recordSource(ctx, sb, sd, sc, jobExists)
	}

	// Create the Job if it doesn't exist yet.
	if !jobExists {
		return r.startBackupJob(ctx, sb, sd, sc, jobName, objectKey)
	}

	// Observe the existing Job.
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			now := metav1.Now()
			sb.Status.CompletedAt = &now
			// Record the artifact size from the set's manifest. Best-effort: a
			// failed read must not flip a successful backup to Failed, so we log
			// and leave sizeBytes unset rather than erroring.
			if cfg, err := s3ConfigFromStorage(ctx, r.Client, sb.Namespace, sb.Spec.Storage); err != nil {
				log.Info("backup completed but reading S3 credentials for size failed; sizeBytes unset", "err", err)
			} else if backup.ClassifyKey(objectKey) != backup.KeySet {
				log.Info("backup completed as a single object (an older operator started it); sizeBytes unset", "key", objectKey)
			} else if m, err := backup.FetchManifest(ctx, cfg, objectKey); err != nil {
				log.Info("backup completed but reading its manifest failed; sizeBytes unset", "err", err)
			} else {
				sb.Status.SizeBytes = 0
				for _, p := range m.Parts {
					sb.Status.SizeBytes += p.Size
				}
			}
			r.setTerminal(ctx, sb, ldapv1alpha1.BackupPhaseCompleted, jobName, objectKey, "BackupCompleted", "backup uploaded to S3")
			return ctrl.Result{}, nil
		case batchv1.JobFailed:
			now := metav1.Now()
			sb.Status.CompletedAt = &now
			// ADR-018 R2: the Job is reaped on the next reconcile, so capture the
			// cause into status now, while its pods still exist.
			msg := jobFailureSummary(job, jobPods(ctx, r.Client, sb.Namespace, jobName))
			r.setTerminal(ctx, sb, ldapv1alpha1.BackupPhaseFailed, jobName, objectKey, "BackupFailed", msg)
			return ctrl.Result{}, nil
		}
	}

	// Still running.
	r.setRunning(ctx, sb, jobName, objectKey, "BackupRunning", "backup Job in progress")
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

// startBackupJob creates the backup Job, or fails the backup on a partSize it
// cannot cut to.
func (r *SlapdBackupReconciler) startBackupJob(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, sd *ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster, jobName, manifestKey string) (ctrl.Result, error) {
	if _, err := backupPartSize(sb.Spec.Storage); err != nil {
		now := metav1.Now()
		sb.Status.CompletedAt = &now
		r.setTerminal(ctx, sb, ldapv1alpha1.BackupPhaseFailed, "", "", "InvalidPartSize", err.Error())
		return ctrl.Result{}, nil
	}
	databases, err := r.clusterDatabases(ctx, sc)
	if err != nil {
		return ctrl.Result{}, err
	}
	// slapcat has to be able to open the volume it is dumping, so the
	// backup Job takes the image the cluster runs (ADR-040, ADR-059),
	// not the operator's current default.
	images, err := clusterDataPlaneImages(ctx, r.Client, sc, r.OperatorImage, r.DefaultImageTag)
	if err != nil {
		return ctrl.Result{}, err
	}
	job := buildBackupJob(sb, sd, sc, images.Images.Init, r.OperatorImage, manifestKey, databases)
	if err := controllerutil.SetControllerReference(sb, job, r.Scheme); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return ctrl.Result{}, fmt.Errorf("create backup Job: %w", err)
	}
	logf.FromContext(ctx).Info("created backup Job", "job", jobName, "key", manifestKey)
	now := metav1.Now()
	sb.Status.StartedAt = &now
	r.setRunning(ctx, sb, jobName, manifestKey, "BackupStarted", "backup Job created")
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

// backupManifestKey computes the key of the backup set's manifest from the
// backup's immutable creation timestamp (so reconciles never produce a
// drifting key): "<prefix>/<cluster>/<database>/<creationTimestamp>/manifest.json".
// The set's parts sit beside it (ADR-014 amendment 2026-12-14).
func backupManifestKey(sb *ldapv1alpha1.SlapdBackup, sc *ldapv1alpha1.SlapdCluster, sd *ldapv1alpha1.SlapdDatabase) string {
	ts := sb.CreationTimestamp.UTC().Format("20060102T150405Z")
	key := sc.Name + "/" + sd.Name + "/" + ts + "/" + backup.ManifestName
	if p := strings.Trim(sb.Spec.Storage.Prefix, "/"); p != "" {
		key = p + "/" + key
	}
	return key
}

// clusterDatabases lists the names of the cluster's SlapdDatabases, sorted,
// for the manifest: a database left out of a backup then shows in the backup
// record itself.
func (r *SlapdBackupReconciler) clusterDatabases(ctx context.Context, sc *ldapv1alpha1.SlapdCluster) ([]string, error) {
	var list ldapv1alpha1.SlapdDatabaseList
	if err := r.List(ctx, &list, client.InNamespace(sc.Namespace)); err != nil {
		return nil, fmt.Errorf("list SlapdDatabases: %w", err)
	}
	var names []string
	for _, sd := range list.Items {
		if sd.Spec.ClusterRef == sc.Name {
			names = append(names, sd.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// recordSource stamps the backup's source circumstances into status: the pod
// the artifact is read from, that pod's contextCSN vector, and a SourceConverged
// condition consuming the cluster's own ReplicationConverged verdict.
//
// Why this exists: a SlapdBackup always slapcats pod-0, but under multi-master
// a write ACKed through the cluster Service seconds earlier may have landed on
// another pod and not yet reached pod-0 — so the artifact can legitimately miss
// it. That is inherent to backing up one replica of a replicating set and is not
// a defect. The defect was that it was SILENT.
//
// Best-effort throughout: a failed CSN read logs and leaves the field unset. A
// backup never fails because its bookkeeping did.
//
// late says the backup Job already exists, i.e. the dump may already have been
// taken. It changes nothing about what is read — only the SourceConverged
// message, which then retracts the lower-bound reading of sourceContextCSN
// (lateRecordingCaveat).
//
// status.SourcePod is NOT written here: the caller stamps it unconditionally on
// every pass, so it has exactly one writer (it is a pure function of the
// cluster, needs no I/O, and must be right even on a pass that skips this).
func (r *SlapdBackupReconciler) recordSource(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, sd *ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster, late bool) {
	log := logf.FromContext(ctx)

	sourcePod := backupSourcePod(sc)
	if late {
		log.Info("recording backup source circumstances late: the record was missing while the Job already existed",
			"backup", sb.Name, "pod", sourcePod)
	}
	setCondition(&sb.Status.Conditions, recordedSourceConvergedCondition(sc, sb.Generation, metav1.Now(), late))

	// SourceSuffixHealthy (ADR-025 C2): is the source pod's suffix entry a real
	// entry, or the hidden glue a multi-site seed race leaves behind — in which
	// case the artifact will fail restore preflight, and this record is how a
	// reader finds out without downloading it. Record-only, best-effort.
	outcome, detail := r.probeSourceSuffix(ctx, sb.Namespace, sd, sc, sourcePod)
	setCondition(&sb.Status.Conditions, sourceSuffixHealthyCondition(outcome, detail, sb.Generation, metav1.Now()))
	if outcome != suffixProbeVisible {
		log.Info("backup source suffix probe not healthy (recorded, backup proceeds)",
			"pod", sourcePod, "suffix", sd.Spec.Suffix, "outcome", outcome, "detail", detail)
	}

	csns, err := r.readSourceContextCSN(ctx, sb.Namespace, sd, sc, sourcePod)
	if err != nil {
		log.Info("backup source contextCSN read failed; status.sourceContextCSN left unset",
			"pod", sourcePod, "suffix", sd.Spec.Suffix, "err", err)
		return
	}
	sb.Status.SourceContextCSN = normalizedCSNVector(csns)
}

// probeSourceSuffix classifies the backup source pod's suffix entry, binding as
// the replication identity (ADR-008, ADR-027). The classification itself is the
// shared suffixprobe.Probe — ordinary base search, then ManageDsaIT to tell a
// hidden glue from a genuinely absent entry (ADR-025). What lives here is only
// how to reach that pod. Best-effort: any transport failure reports
// suffixProbeError.
func (r *SlapdBackupReconciler) probeSourceSuffix(ctx context.Context, ns string, sd *ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster, sourcePod string) (suffixProbeOutcome, string) {
	if sd.Spec.Suffix == "" {
		return suffixProbeError, fmt.Sprintf("database %q has no suffix", sd.Name)
	}
	host := fmt.Sprintf("%s.%s-headless.%s.svc.%s", sourcePod, sc.Name, ns, r.clusterDomain())
	bindDNs := csnBindDNs(sd.Name)
	bindPW, err := r.replicationPassword(ctx, ns, sd)
	if err != nil {
		return suffixProbeError, err.Error()
	}

	conn, err := dialPod(ctx, r.Client, sc, r.clusterDomain(), host)
	if err != nil {
		return suffixProbeError, err.Error()
	}
	defer closeConn(ctx, conn)
	// Same identities as the CSN queries of this cluster's own pods
	// (csnBindDNs): the node-local replication identity.
	var bindErr error
	for _, dn := range bindDNs {
		if bindErr = conn.Bind(dn, bindPW); bindErr == nil {
			break
		}
	}
	if bindErr != nil {
		return suffixProbeError, bindErr.Error()
	}

	obs := suffixprobe.Probe(conn, sd.Spec.Suffix)
	return obs.Outcome, obs.Detail
}

// readSourceContextCSN reads contextCSN off the backup's source pod, using the
// database's replication bind credentials — the same identity and the same
// per-pod headless-DNS path the SlapdCluster controller's CSN monitoring uses
// (ADR-008), so it works wherever that already works.
func (r *SlapdBackupReconciler) readSourceContextCSN(ctx context.Context, ns string, sd *ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster, sourcePod string) ([]string, error) {
	if sd.Spec.Suffix == "" {
		return nil, fmt.Errorf("database %q has no suffix", sd.Name)
	}
	host := fmt.Sprintf("%s.%s-headless.%s.svc.%s", sourcePod, sc.Name, ns, r.clusterDomain())
	bindPW, err := r.replicationPassword(ctx, ns, sd)
	if err != nil {
		return nil, err
	}
	conn, err := dialPod(ctx, r.Client, sc, r.clusterDomain(), host)
	if err != nil {
		return nil, err
	}
	defer closeConn(ctx, conn)
	return readCSNOnConn(conn, host, sd.Spec.Suffix, csnBindDNs(sd.Name), bindPW)
}

// replicationPassword reads a database's replication bind password from its
// credentials Secret (mirrors the SlapdCluster controller's listDatabaseInfo).
func (r *SlapdBackupReconciler) replicationPassword(ctx context.Context, ns string, sd *ldapv1alpha1.SlapdDatabase) (string, error) {
	secretName := sd.Name + "-credentials"
	if sd.Spec.Credentials.SecretName != "" {
		secretName = sd.Spec.Credentials.SecretName
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, client.ObjectKey{Name: secretName, Namespace: ns}, secret); err != nil {
		return "", fmt.Errorf("read %s: %w", secretName, err)
	}
	pw := string(secret.Data[secretKeyReplicationPassword])
	if pw == "" {
		return "", fmt.Errorf("secret %s has no replication-password", secretName)
	}
	return pw, nil
}

func (r *SlapdBackupReconciler) setPending(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, reason, msg string) {
	sb.Status.Phase = ldapv1alpha1.BackupPhasePending
	r.patchStatus(ctx, sb, metav1.ConditionFalse, reason, msg)
}

func (r *SlapdBackupReconciler) setRunning(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, jobName, key, reason, msg string) {
	sb.Status.Phase = ldapv1alpha1.BackupPhaseRunning
	sb.Status.JobName = jobName
	sb.Status.Path = key
	r.patchStatus(ctx, sb, metav1.ConditionFalse, reason, msg)
}

func (r *SlapdBackupReconciler) setTerminal(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, phase ldapv1alpha1.SlapdBackupPhase, jobName, key, reason, msg string) {
	sb.Status.Phase = phase
	sb.Status.JobName = jobName
	sb.Status.Path = key
	condStatus := metav1.ConditionFalse
	if phase == ldapv1alpha1.BackupPhaseCompleted {
		condStatus = metav1.ConditionTrue
	}
	r.patchStatus(ctx, sb, condStatus, reason, msg)
}

// patchStatus server-side-applies the backup's status subresource. The full
// sb.Status is sent so SSA preserves fields this manager previously set
// (e.g. StartedAt) across reconciles.
func (r *SlapdBackupReconciler) patchStatus(ctx context.Context, sb *ldapv1alpha1.SlapdBackup, condStatus metav1.ConditionStatus, reason, msg string) {
	sb.Status.ObservedGeneration = sb.Generation
	setCondition(&sb.Status.Conditions, metav1.Condition{
		Type:               "Complete",
		Status:             condStatus,
		Reason:             reason,
		Message:            msg,
		LastTransitionTime: metav1.Now(),
		ObservedGeneration: sb.Generation,
	})

	statusPatch := &ldapv1alpha1.SlapdBackup{
		APIVersion: ldapv1alpha1.GroupVersion.String(),
		Kind:       "SlapdBackup",
		Name:       sb.Name,
		Namespace:  sb.Namespace,
	}
	statusPatch.Status = sb.Status
	ac, err := applyConfiguration(statusPatch)
	if err != nil {
		logf.FromContext(ctx).Error(err, "failed to build SlapdBackup status apply configuration")
		return
	}
	if err := r.Status().Apply(ctx, ac, client.ForceOwnership, client.FieldOwner(backupFieldManager)); err != nil {
		logf.FromContext(ctx).Error(err, "failed to patch SlapdBackup status")
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *SlapdBackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ldapv1alpha1.SlapdBackup{}).
		Owns(&batchv1.Job{}).
		Complete(r)
}
