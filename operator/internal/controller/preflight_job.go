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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

// The restore preflight runs in a Job, never in the operator pod (ADR-014
// amendment 2026-12-14, decision 3): one short Job per database and restore
// attempt, on the operator image, with the restore Jobs' storage settings. It
// reports through its container's termination message (backup.PreflightResult).

const (
	// preflightContainerName is the preflight Job's one container.
	preflightContainerName = "preflight"
	// preflightComponent is the preflight Job's app.kubernetes.io/component.
	preflightComponent = "restore-preflight"
	// preflightDeadline bounds a preflight Job, pending pod included: a Job
	// that cannot start (an image it cannot pull, a Secret that is missing)
	// fails at this point and the restore reports it.
	preflightDeadline = time.Hour
	// preflightRetryAfter is how long a refused source stands before the
	// preflight runs again, as before the Job: the source may be repaired.
	preflightRetryAfter = 30 * time.Second
)

// preflightState is where one database's preflight Job stands.
type preflightState int

const (
	preflightRunning preflightState = iota
	preflightPassed
	preflightFailed
)

// preflightOutcome is the operator's reading of one preflight Job.
type preflightOutcome struct {
	state preflightState
	// result is the Job's verdict, on a pass.
	result backup.PreflightResult
	// message is why a preflight failed, or why a running one is stuck.
	message string
	// retryAt is when a failed preflight's Job may be replaced by a new one.
	retryAt time.Time
}

// preflightJobName is deterministic per restore attempt and source: the
// restore id, and a hash of everything the Job checks (storage, key, suffix).
// A Job for an earlier attempt, or for a source since changed, has another
// name and is never read.
func preflightJobName(sd *ldapv1alpha1.SlapdDatabase, restoreID string, st ldapv1alpha1.S3StorageSpec, key string) string {
	// The whole storage struct, so a field added later is covered.
	storage, _ := json.Marshal(st)
	sum := sha256.Sum256([]byte(string(storage) + "\x00" + key + "\x00" + sd.Spec.Suffix))
	// <db, at most 24>-preflight-<id>-<8 hex>: at most 50 characters.
	base := sd.Name
	if len(base) > 24 {
		base = base[:24]
	}
	return fmt.Sprintf("%s-preflight-%s-%s", base, restoreID, hex.EncodeToString(sum[:4]))
}

// preflightOutcomeOf reads a preflight Job and its pods. Pure. Only a pass the
// Job itself reports is a pass: a verdict is read only from a pod this Job
// owns (its UID), never from a Job being deleted, and a Job that ended
// without a readable verdict failed.
func preflightOutcomeOf(job *batchv1.Job, pods []corev1.Pod, now time.Time) preflightOutcome {
	if job.DeletionTimestamp != nil {
		return preflightOutcome{state: preflightRunning, message: fmt.Sprintf("waiting for preflight Job %s to be deleted", job.Name)}
	}
	owned := podsOwnedBy(pods, job.UID)
	complete, failed := jobTerminalState(job)
	if !complete && !failed {
		return preflightOutcome{state: preflightRunning, message: waitingReason(job.Name, owned)}
	}
	fail := func(msg string) preflightOutcome {
		return preflightOutcome{state: preflightFailed, message: msg, retryAt: jobFinishedAt(job, now).Add(preflightRetryAfter)}
	}
	res, err := backup.ParsePreflightResult(terminationMessage(owned, preflightContainerName))
	switch {
	case err == nil && res.Verdict == backup.PreflightFail:
		return fail(res.Reason)
	case failed:
		// No refusal of its own: the Job did not get to a verdict (it timed
		// out, crashed or could not start), or reported a pass and still
		// failed, which is not trusted either.
		return fail("preflight Job " + job.Name + " failed: " + jobFailureSummary(job, owned))
	case err != nil:
		return fail(fmt.Sprintf("preflight Job %s completed without a readable verdict: %v", job.Name, err))
	default:
		return preflightOutcome{state: preflightPassed, result: res}
	}
}

// podsOwnedBy keeps the pods whose controller is the Job with uid: a pod of a
// deleted Job of the same name still carries its job-name label.
func podsOwnedBy(pods []corev1.Pod, uid types.UID) []corev1.Pod {
	var out []corev1.Pod
	for _, p := range pods {
		for _, o := range p.OwnerReferences {
			if o.UID == uid {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// terminationMessage is the message the named container left when it
// terminated, from the first pod that has one.
func terminationMessage(pods []corev1.Pod, container string) string {
	for _, p := range pods {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name == container && cs.State.Terminated != nil && cs.State.Terminated.Message != "" {
				return cs.State.Terminated.Message
			}
		}
	}
	return ""
}

// waitingReason says why a running Job's container has not started, or "".
func waitingReason(jobName string, pods []corev1.Pod) string {
	for _, p := range pods {
		for _, cs := range p.Status.ContainerStatuses {
			if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" {
				return fmt.Sprintf("preflight Job %s cannot start: %s: %s", jobName, w.Reason, w.Message)
			}
		}
	}
	return ""
}

// jobFinishedAt is when a finished Job reached its terminal condition.
func jobFinishedAt(job *batchv1.Job, now time.Time) time.Time {
	for _, c := range job.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue &&
			!c.LastTransitionTime.IsZero() {
			return c.LastTransitionTime.Time
		}
	}
	return now
}

// buildPreflightJob constructs one database's preflight Job. It mounts no
// volume: the set streams through the check and is discarded.
func buildPreflightJob(sc *ldapv1alpha1.SlapdCluster, sd *ldapv1alpha1.SlapdDatabase, st ldapv1alpha1.S3StorageSpec, key, operatorImage string) *batchv1.Job {
	noEsc := false
	args := append([]string{"restore-preflight", argKey, key, "--suffix", sd.Spec.Suffix}, s3StoreArgs(st)...)
	// A refusal is the Job's answer, not a fault to retry: the operator
	// replaces the Job after preflightRetryAfter.
	backoff := int32(0)
	deadline := int64(preflightDeadline.Seconds())
	ttl := int32(600) // ADR-018 R4: a backstop; the restore reaps it by its id
	return withStoreIdentity(&batchv1.Job{
		Name:      preflightJobName(sd, sc.Status.Restore.ID, st, key),
		Namespace: sc.Namespace,
		Labels: withOperatorLabels(sc.Name, map[string]string{
			labelName:                             appName,
			labelInstance:                         sc.Name,
			labelComponent:                        preflightComponent,
			"ldap.chuck-chuck-chuck.net/database": sd.Name,
			restoreIDLabel:                        sc.Status.Restore.ID,
		}),
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: withOperatorLabels(sc.Name, nil)},
				Spec: corev1.PodSpec{
					RestartPolicy:    corev1.RestartPolicyNever,
					SecurityContext:  backupPodSecurityContext(sc),
					ImagePullSecrets: sc.Spec.ImagePullSecrets,
					Containers: []corev1.Container{{
						Name:    preflightContainerName,
						Image:   operatorImage,
						Command: []string{operatorBinary},
						Args:    args,
						Env:     s3CredentialEnv(st),
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &noEsc,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}},
						},
					}},
				},
			},
		},
	}, st)
}
