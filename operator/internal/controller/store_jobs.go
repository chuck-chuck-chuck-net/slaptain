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
	"fmt"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

// The operator never talks to the object store (ADR-014 amendment 2026-12-14,
// decision 3): what it needs from a store operation comes back from the Job
// that ran it.

// uploadContainerName is the backup Job's upload container.
const uploadContainerName = "upload"

// uploadReport reads what a completed backup Job uploaded from its upload
// container's termination message. Only a report from a pod the Job owns, for
// the key the backup records, counts.
func uploadReport(job *batchv1.Job, pods []corev1.Pod, manifestKey string) (backup.UploadResult, error) {
	res, err := backup.ParseUploadResult(terminationMessage(podsOwnedBy(pods, job.UID), uploadContainerName))
	if err != nil {
		return backup.UploadResult{}, err
	}
	if res.ManifestKey != manifestKey {
		return backup.UploadResult{}, fmt.Errorf("upload report names %s, the backup records %s", res.ManifestKey, manifestKey)
	}
	return res, nil
}

// pruneAction is what retention does next for one expired backup.
type pruneAction int

const (
	// pruneDeleteRecord: nothing in the store (or it is gone); delete the
	// SlapdBackup, then reap a finished prune Job.
	pruneDeleteRecord pruneAction = iota
	// pruneStartJob: create the prune Job.
	pruneStartJob
	// pruneWait: the prune Job is running or being deleted.
	pruneWait
	// pruneRetry: the prune Job failed; reap it, keep the record, retry on a
	// later pass.
	pruneRetry
)

// pruneStep decides retention's next step for an expired backup from its
// prune Job (nil when there is none). Pure.
func pruneStep(sb *ldapv1alpha1.SlapdBackup, job *batchv1.Job) pruneAction {
	switch {
	case job == nil && sb.Status.Path == "":
		return pruneDeleteRecord
	case job == nil:
		return pruneStartJob
	case job.DeletionTimestamp != nil:
		return pruneWait
	}
	switch complete, failed := jobTerminalState(job); {
	case complete:
		return pruneDeleteRecord
	case failed:
		return pruneRetry
	default:
		return pruneWait
	}
}

// pruneJobName is one Job per expired backup: a double reconcile finds the
// Job it created (ADR-001).
func pruneJobName(sb *ldapv1alpha1.SlapdBackup) string {
	return sb.Name + "-prune"
}

// buildPruneJob constructs the Job that deletes an expired backup from the
// store: a set whole, manifest first, found by listing its prefix; a single
// object as it is. sc gives the pod security context and pull secrets, and
// may be nil when the backup's cluster is gone.
func buildPruneJob(ssb *ldapv1alpha1.SlapdScheduledBackup, sb *ldapv1alpha1.SlapdBackup, sc *ldapv1alpha1.SlapdCluster, operatorImage string) *batchv1.Job {
	noEsc := false
	podSC := defaultJobPodSecurityContext()
	var pullSecrets []corev1.LocalObjectReference
	labels := map[string]string{
		labelName:                           appName,
		labelComponent:                      "backup-prune",
		"ldap.chuck-chuck-chuck.net/backup": sb.Name,
	}
	if sc != nil {
		podSC, pullSecrets = backupPodSecurityContext(sc), sc.Spec.ImagePullSecrets
		labels = withOperatorLabels(sc.Name, labels)
		labels[labelInstance] = sc.Name
	}
	backoff := int32(2)
	ttl := int32(600) // ADR-018 R4: a backstop; retention reaps it
	return withStoreIdentity(&batchv1.Job{
		Name:      pruneJobName(sb),
		Namespace: ssb.Namespace,
		Labels:    labels,
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:    corev1.RestartPolicyNever,
					SecurityContext:  podSC,
					ImagePullSecrets: pullSecrets,
					Containers: []corev1.Container{{
						Name:    "delete",
						Image:   operatorImage,
						Command: []string{operatorBinary},
						Args:    append([]string{"backup-delete", argKey, sb.Status.Path}, s3StoreArgs(sb.Spec.Storage)...),
						Env:     s3CredentialEnv(sb.Spec.Storage),
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &noEsc,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}},
						},
					}},
				},
			},
		},
	}, sb.Spec.Storage)
}
