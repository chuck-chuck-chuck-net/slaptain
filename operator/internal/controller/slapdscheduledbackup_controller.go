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
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

const (
	scheduledBackupFieldManager = "slapdscheduledbackup-controller"
	// scheduledBackupLabel links emitted SlapdBackups back to their schedule.
	scheduledBackupLabel = "ldap.chuck-chuck-chuck.net/scheduled-backup"
	// maxMissedSchedules caps backfill scanning so a long-paused schedule doesn't
	// spin. We only ever create the single most-recent due backup, never backfill.
	maxMissedSchedules = 100
)

// SlapdScheduledBackupReconciler reconciles a SlapdScheduledBackup object: it
// emits owned SlapdBackup objects on a cron schedule and prunes old ones (and
// their S3 objects) per the retention policy. See ADR-014.
type SlapdScheduledBackupReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// OperatorImage runs the prune Jobs, which delete expired backups from
	// the store.
	OperatorImage string
}

// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdscheduledbackups,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdscheduledbackups/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdbackups,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch

func (r *SlapdScheduledBackupReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	ssb := &ldapv1alpha1.SlapdScheduledBackup{}
	if err := r.Get(ctx, req.NamespacedName, ssb); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if ssb.Spec.Suspend {
		ssb.Status.NextScheduleTime = nil
		r.patchStatus(ctx, ssb, metav1.ConditionFalse, "Suspended", "scheduling is suspended via spec.suspend")
		return ctrl.Result{}, nil
	}

	sched, err := cron.ParseStandard(ssb.Spec.Schedule)
	if err != nil {
		// Invalid cron — surface and wait for a spec fix (no tight requeue).
		r.patchStatus(ctx, ssb, metav1.ConditionFalse, "InvalidSchedule", fmt.Sprintf("invalid schedule %q: %v", ssb.Spec.Schedule, err))
		return ctrl.Result{}, nil
	}

	now := time.Now()

	// Create a backup if one is due (only the most recent due time; no backfill).
	if scheduledTime := r.dueTime(ssb, sched, now); !scheduledTime.IsZero() {
		name := scheduledBackupName(ssb, scheduledTime)
		sb := &ldapv1alpha1.SlapdBackup{
			Name:      name,
			Namespace: ssb.Namespace,
			Labels:    map[string]string{scheduledBackupLabel: ssb.Name},
			Spec: ldapv1alpha1.SlapdBackupSpec{
				DatabaseRef: ssb.Spec.DatabaseRef,
				Storage:     ssb.Spec.Storage,
				Compression: ssb.Spec.Compression,
				PodAffinity: ssb.Spec.PodAffinity,
			},
		}
		if err := controllerutil.SetControllerReference(ssb, sb, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, sb); err != nil && !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, fmt.Errorf("create scheduled SlapdBackup: %w", err)
		}
		st := metav1.NewTime(scheduledTime)
		ssb.Status.LastScheduleTime = &st
		ssb.Status.LastBackupRef = name
		log.Info("created scheduled backup", "backup", name, "scheduledTime", scheduledTime)
	}

	// Prune old backups (best-effort; a failure here must not block scheduling).
	pruning, err := r.enforceRetention(ctx, ssb, now)
	if err != nil {
		log.Error(err, "retention pruning failed")
	}

	next := sched.Next(now)
	nt := metav1.NewTime(next)
	ssb.Status.NextScheduleTime = &nt
	r.patchStatus(ctx, ssb, metav1.ConditionTrue, "Scheduled", fmt.Sprintf("next backup at %s", next.Format(time.RFC3339)))

	requeue := time.Until(next)
	if pruning && requeue > pruneRequeue {
		// A prune Job is not watched; look again soon.
		requeue = pruneRequeue
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// pruneRequeue is how soon retention looks at a prune Job again.
const pruneRequeue = 10 * time.Second

// dueTime returns the most recent scheduled time in (lastRun, now], or the zero
// time if no backup is due. Immediate fires once on first reconcile.
func (r *SlapdScheduledBackupReconciler) dueTime(ssb *ldapv1alpha1.SlapdScheduledBackup, sched cron.Schedule, now time.Time) time.Time {
	if ssb.Spec.Immediate && ssb.Status.LastScheduleTime == nil {
		return now
	}

	earliest := ssb.CreationTimestamp.Time
	if ssb.Status.LastScheduleTime != nil {
		earliest = ssb.Status.LastScheduleTime.Time
	}

	var last time.Time
	count := 0
	for t := sched.Next(earliest); !t.After(now); t = sched.Next(t) {
		last = t
		if count++; count > maxMissedSchedules {
			break
		}
	}
	return last
}

// enforceRetention deletes Completed backups (and their S3 objects) beyond
// maxCount or older than maxAge. Running/Pending/Failed backups are left alone:
// in-progress ones must not be touched, and failed ones are kept for inspection.
func (r *SlapdScheduledBackupReconciler) enforceRetention(ctx context.Context, ssb *ldapv1alpha1.SlapdScheduledBackup, now time.Time) (bool, error) {
	ret := ssb.Spec.Retention
	if ret.MaxCount == 0 && ret.MaxAge == "" {
		return false, nil
	}

	var list ldapv1alpha1.SlapdBackupList
	if err := r.List(ctx, &list,
		client.InNamespace(ssb.Namespace),
		client.MatchingLabels{scheduledBackupLabel: ssb.Name},
	); err != nil {
		return false, fmt.Errorf("list scheduled backups: %w", err)
	}

	completed := make([]ldapv1alpha1.SlapdBackup, 0, len(list.Items))
	for _, sb := range list.Items {
		if sb.Status.Phase == ldapv1alpha1.BackupPhaseCompleted {
			completed = append(completed, sb)
		}
	}
	// Newest first.
	sort.Slice(completed, func(i, j int) bool {
		return backupTime(&completed[i]).After(backupTime(&completed[j]))
	})

	prune := map[string]*ldapv1alpha1.SlapdBackup{}
	if ret.MaxCount > 0 && len(completed) > int(ret.MaxCount) {
		for i := int(ret.MaxCount); i < len(completed); i++ {
			prune[completed[i].Name] = &completed[i]
		}
	}
	if ret.MaxAge != "" {
		if d, err := time.ParseDuration(ret.MaxAge); err == nil {
			cutoff := now.Add(-d)
			for i := range completed {
				if backupTime(&completed[i]).Before(cutoff) {
					prune[completed[i].Name] = &completed[i]
				}
			}
		} else {
			return false, fmt.Errorf("invalid retention.maxAge %q: %w", ret.MaxAge, err)
		}
	}

	pending := false
	for _, sb := range prune {
		busy, err := r.prune(ctx, ssb, sb)
		if err != nil {
			logf.FromContext(ctx).Error(err, "pruning a backup failed; retrying on a later pass", "backup", sb.Name)
		}
		pending = pending || busy || err != nil
	}
	return pending, nil
}

// prune takes one expired backup one step further: its objects are deleted
// by a Job (the operator never talks to the store, ADR-014 amendment
// 2026-12-14, decision 3), then the record goes, then the Job is reaped
// (ADR-018). Returns whether the backup is still on its way out.
func (r *SlapdScheduledBackupReconciler) prune(ctx context.Context, ssb *ldapv1alpha1.SlapdScheduledBackup, sb *ldapv1alpha1.SlapdBackup) (bool, error) {
	log := logf.FromContext(ctx)
	jobName := pruneJobName(sb)
	var job *batchv1.Job
	existing := &batchv1.Job{}
	switch err := r.Get(ctx, client.ObjectKey{Name: jobName, Namespace: sb.Namespace}, existing); {
	case err == nil:
		job = existing
	case !apierrors.IsNotFound(err):
		return true, err
	}

	switch pruneStep(sb, job) {
	case pruneStartJob:
		if r.OperatorImage == "" {
			return true, fmt.Errorf("operator image not configured (OPERATOR_IMAGE env); cannot run the prune Job")
		}
		job = buildPruneJob(ssb, sb, r.backupCluster(ctx, ssb), r.OperatorImage)
		if err := controllerutil.SetControllerReference(ssb, job, r.Scheme); err != nil {
			return true, err
		}
		if err := r.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return true, fmt.Errorf("create prune Job %s: %w", jobName, err)
		}
		log.Info("created prune Job", "backup", sb.Name, "job", jobName, "key", sb.Status.Path)
		return true, nil
	case pruneWait:
		return true, nil
	case pruneRetry:
		msg := jobFailureSummary(job, jobPods(ctx, r.Client, sb.Namespace, jobName))
		if err := reapJob(ctx, r.Client, sb.Namespace, jobName); err != nil {
			return true, err
		}
		return true, fmt.Errorf("prune Job %s failed, the backup is kept: %s", jobName, msg)
	}
	// pruneDeleteRecord: the store holds nothing of it any more.
	if err := r.Delete(ctx, sb); err != nil && !apierrors.IsNotFound(err) {
		return true, fmt.Errorf("delete pruned backup %s: %w", sb.Name, err)
	}
	if job != nil {
		if err := reapJob(ctx, r.Client, sb.Namespace, jobName); err != nil {
			return true, err
		}
	}
	log.Info("pruned backup", "backup", sb.Name, "key", sb.Status.Path)
	return false, nil
}

// backupCluster is the SlapdCluster the scheduled backup's database belongs
// to, for the prune Job's pod security context and pull secrets; nil when it
// cannot be read.
func (r *SlapdScheduledBackupReconciler) backupCluster(ctx context.Context, ssb *ldapv1alpha1.SlapdScheduledBackup) *ldapv1alpha1.SlapdCluster {
	sd := &ldapv1alpha1.SlapdDatabase{}
	if err := r.Get(ctx, client.ObjectKey{Name: ssb.Spec.DatabaseRef, Namespace: ssb.Namespace}, sd); err != nil {
		return nil
	}
	sc := &ldapv1alpha1.SlapdCluster{}
	if err := r.Get(ctx, client.ObjectKey{Name: sd.Spec.ClusterRef, Namespace: ssb.Namespace}, sc); err != nil {
		return nil
	}
	return sc
}

// backupTime is the timestamp used to order/age a backup: its completion time
// when known, otherwise its creation time.
func backupTime(sb *ldapv1alpha1.SlapdBackup) time.Time {
	if sb.Status.CompletedAt != nil {
		return sb.Status.CompletedAt.Time
	}
	return sb.CreationTimestamp.Time
}

// scheduledBackupName is deterministic per scheduled time so a re-reconcile of
// the same tick does not create a duplicate. The schedule name is capped so the
// result stays within the 63-char object-name limit.
func scheduledBackupName(ssb *ldapv1alpha1.SlapdScheduledBackup, t time.Time) string {
	prefix := ssb.Name
	if len(prefix) > 40 {
		prefix = prefix[:40]
	}
	return fmt.Sprintf("%s-%d", prefix, t.Unix())
}

func (r *SlapdScheduledBackupReconciler) patchStatus(ctx context.Context, ssb *ldapv1alpha1.SlapdScheduledBackup, condStatus metav1.ConditionStatus, reason, msg string) {
	ssb.Status.ObservedGeneration = ssb.Generation
	setCondition(&ssb.Status.Conditions, metav1.Condition{
		Type:               "Active",
		Status:             condStatus,
		Reason:             reason,
		Message:            msg,
		LastTransitionTime: metav1.Now(),
		ObservedGeneration: ssb.Generation,
	})

	statusPatch := &ldapv1alpha1.SlapdScheduledBackup{
		APIVersion: ldapv1alpha1.GroupVersion.String(),
		Kind:       "SlapdScheduledBackup",
		Name:       ssb.Name,
		Namespace:  ssb.Namespace,
	}
	statusPatch.Status = ssb.Status
	ac, err := applyConfiguration(statusPatch)
	if err != nil {
		logf.FromContext(ctx).Error(err, "failed to build SlapdScheduledBackup status apply configuration")
		return
	}
	if err := r.Status().Apply(ctx, ac, client.ForceOwnership, client.FieldOwner(scheduledBackupFieldManager)); err != nil {
		logf.FromContext(ctx).Error(err, "failed to patch SlapdScheduledBackup status")
	}
}

// SetupWithManager sets up the controller with the Manager. Owns the SlapdBackup
// objects it emits so completions re-trigger retention pruning.
func (r *SlapdScheduledBackupReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ldapv1alpha1.SlapdScheduledBackup{}).
		Owns(&ldapv1alpha1.SlapdBackup{}).
		Complete(r)
}
