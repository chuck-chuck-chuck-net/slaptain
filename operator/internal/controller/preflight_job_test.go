/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

var preflightNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func preflightTestJob(cond batchv1.JobConditionType, reason string) *batchv1.Job {
	j := &batchv1.Job{Name: "db-preflight-abc123-0123abcd", Namespace: "ns", UID: "job-uid"}
	if cond != "" {
		j.Status.Conditions = []batchv1.JobCondition{{
			Type: cond, Status: corev1.ConditionTrue, Reason: reason,
			LastTransitionTime: metav1.NewTime(preflightNow.Add(-10 * time.Second)),
		}}
	}
	return j
}

// preflightTestPod is a pod of the Job with owner uid, its preflight
// container terminated with exit code and message (running when code < 0).
func preflightTestPod(owner types.UID, code int32, msg string) corev1.Pod {
	p := corev1.Pod{Name: "db-preflight-x", Namespace: "ns",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "db-preflight-abc123-0123abcd", UID: owner}}}
	cs := corev1.ContainerStatus{Name: preflightContainerName}
	if code >= 0 {
		cs.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: code, Message: msg}
	} else {
		cs.State.Running = &corev1.ContainerStateRunning{}
	}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	return p
}

func TestPreflightOutcomeOf(t *testing.T) {
	pass := backup.PreflightResult{Verdict: backup.PreflightPass, Entries: 42, Verified: true}
	single := backup.PreflightResult{Verdict: backup.PreflightPass}
	refused := backup.NewPreflightResult(true, 0, &backup.PartError{Part: "part-0002.ldif.gz",
		Err: errString("backup set p/: part part-0002.ldif.gz has sha256 ab, the manifest records cd")})
	retry := preflightNow.Add(-10 * time.Second).Add(preflightRetryAfter)

	waiting := preflightTestPod("job-uid", -1, "")
	waiting.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
		Reason: "CreateContainerConfigError", Message: `secret "s3" not found`}}

	deleting := preflightTestJob(batchv1.JobComplete, "")
	deleting.DeletionTimestamp = &metav1.Time{Time: preflightNow}

	cases := []struct {
		name      string
		job       *batchv1.Job
		pods      []corev1.Pod
		wantState preflightState
		wantRes   backup.PreflightResult
		wantMsg   []string // substrings of message
		wantRetry time.Time
	}{
		{name: "running", job: preflightTestJob("", ""),
			pods: []corev1.Pod{preflightTestPod("job-uid", -1, "")}, wantState: preflightRunning},
		{name: "cannot start: reported while it waits", job: preflightTestJob("", ""),
			pods: []corev1.Pod{waiting}, wantState: preflightRunning,
			wantMsg: []string{"CreateContainerConfigError", `secret "s3" not found`}},
		{name: "verified set passes", job: preflightTestJob(batchv1.JobComplete, ""),
			pods: []corev1.Pod{preflightTestPod("job-uid", 0, pass.Encode())}, wantState: preflightPassed, wantRes: pass},
		{name: "single object passes unverified", job: preflightTestJob(batchv1.JobComplete, ""),
			pods: []corev1.Pod{preflightTestPod("job-uid", 0, single.Encode())}, wantState: preflightPassed, wantRes: single},
		{name: "damaged part refused, naming it", job: preflightTestJob(batchv1.JobFailed, jobReasonBackoff),
			pods: []corev1.Pod{preflightTestPod("job-uid", 1, refused.Encode())}, wantState: preflightFailed,
			wantMsg: []string{"part-0002.ldif.gz", "sha256"}, wantRetry: retry},
		{name: "complete without a verdict is not a pass", job: preflightTestJob(batchv1.JobComplete, ""),
			pods: nil, wantState: preflightFailed, wantMsg: []string{wantVerdict}, wantRetry: retry},
		{name: "complete with an unreadable verdict is not a pass", job: preflightTestJob(batchv1.JobComplete, ""),
			pods: []corev1.Pod{preflightTestPod("job-uid", 0, "Error: boom")}, wantState: preflightFailed,
			wantMsg: []string{wantVerdict}, wantRetry: retry},
		{name: "a pass from a pod of another Job is not trusted", job: preflightTestJob(batchv1.JobComplete, ""),
			pods: []corev1.Pod{preflightTestPod("stale-uid", 0, pass.Encode())}, wantState: preflightFailed,
			wantMsg: []string{wantVerdict}, wantRetry: retry},
		{name: "a pass from a failed Job is not trusted", job: preflightTestJob(batchv1.JobFailed, jobReasonBackoff),
			pods: []corev1.Pod{preflightTestPod("job-uid", 0, pass.Encode())}, wantState: preflightFailed,
			wantMsg: []string{jobReasonBackoff}, wantRetry: retry},
		{name: "timed out", job: preflightTestJob(batchv1.JobFailed, "DeadlineExceeded"),
			pods: nil, wantState: preflightFailed, wantMsg: []string{"DeadlineExceeded"}, wantRetry: retry},
		{name: "crashed without a verdict", job: preflightTestJob(batchv1.JobFailed, jobReasonBackoff),
			pods: []corev1.Pod{preflightTestPod("job-uid", 2, "")}, wantState: preflightFailed,
			wantMsg: []string{"exited 2"}, wantRetry: retry},
		{name: "a Job being deleted is not read", job: deleting,
			pods: []corev1.Pod{preflightTestPod("job-uid", 0, pass.Encode())}, wantState: preflightRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := preflightOutcomeOf(tc.job, tc.pods, preflightNow)
			if got.state != tc.wantState {
				t.Fatalf("state = %d (%q), want %d", got.state, got.message, tc.wantState)
			}
			if got.result != tc.wantRes {
				t.Errorf("result = %+v, want %+v", got.result, tc.wantRes)
			}
			for _, s := range tc.wantMsg {
				if !strings.Contains(got.message, s) {
					t.Errorf("message %q does not mention %q", got.message, s)
				}
			}
			if !got.retryAt.Equal(tc.wantRetry) {
				t.Errorf("retryAt = %v, want %v", got.retryAt, tc.wantRetry)
			}
		})
	}
}

const (
	jobReasonBackoff = "BackoffLimitExceeded"
	wantVerdict      = "verdict"
)

type errString string

func (e errString) Error() string { return string(e) }

// One Job per restore attempt and source: a double reconcile finds the Job it
// created (ADR-001), an earlier attempt's Job or one for a source since
// changed is never read.
func TestPreflightJobName(t *testing.T) {
	sd := &ldapv1alpha1.SlapdDatabase{Name: "a-database-with-a-rather-long-name-indeed"}
	st := ldapv1alpha1.S3StorageSpec{Bucket: "b", Endpoint: "http://s3", CredentialsSecretName: "s3"}
	key := "p/c/d/20261215T100000Z/manifest.json"
	sd.Spec.Suffix = "dc=example,dc=org"
	base := preflightJobName(sd, "abc123", st, key)
	if again := preflightJobName(sd, "abc123", st, key); again != base {
		t.Fatalf("not deterministic: %q then %q", base, again)
	}
	if len(base) > 63 {
		t.Fatalf("%q is %d characters, over the 63 a Job's name may have", base, len(base))
	}
	otherSt := st
	otherSt.Bucket = "b2"
	otherSuffix := sd.DeepCopy()
	otherSuffix.Spec.Suffix = "dc=other"
	for name, n := range map[string]string{
		"another attempt": preflightJobName(sd, "def456", st, key),
		"another key":     preflightJobName(sd, "abc123", st, "p/c/d/20261216T100000Z/manifest.json"),
		"another storage": preflightJobName(sd, "abc123", otherSt, key),
		"another suffix":  preflightJobName(otherSuffix, "abc123", st, key),
	} {
		if n == base {
			t.Errorf("%s keeps the name %q", name, base)
		}
	}
}

func TestBuildPreflightJob(t *testing.T) {
	sc := &ldapv1alpha1.SlapdCluster{Name: testClusterName, Namespace: "ns"}
	sc.Status.Restore = &ldapv1alpha1.SlapdClusterRestoreStatus{ID: "abc123"}
	sd := &ldapv1alpha1.SlapdDatabase{Name: "preflight-db", Spec: ldapv1alpha1.SlapdDatabaseSpec{Suffix: "dc=preflight,dc=example"}}
	st := ldapv1alpha1.S3StorageSpec{Bucket: "b", Endpoint: "http://s3:7070", Region: "us-east-1",
		InsecureTLS: true, CredentialsSecretName: "s3"}
	key := "p/c/d/T/manifest.json"
	job := buildPreflightJob(sc, sd, st, key, "op:img")

	if job.Name != preflightJobName(sd, "abc123", st, key) || job.Namespace != "ns" {
		t.Errorf("Job %s/%s", job.Namespace, job.Name)
	}
	if job.Labels[restoreIDLabel] != "abc123" || job.Labels[labelComponent] != preflightComponent {
		t.Errorf("labels %v: the restore id selects it for reaping (ADR-018)", job.Labels)
	}
	spec := job.Spec
	if spec.BackoffLimit == nil || *spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit %v: a refusal is final for the Job; the operator retries", spec.BackoffLimit)
	}
	if spec.ActiveDeadlineSeconds == nil || *spec.ActiveDeadlineSeconds != int64(preflightDeadline.Seconds()) {
		t.Errorf("activeDeadlineSeconds %v", spec.ActiveDeadlineSeconds)
	}
	if spec.TTLSecondsAfterFinished == nil {
		t.Error("no TTL backstop (ADR-018 R4)")
	}
	pod := spec.Template.Spec
	if len(pod.Volumes) != 0 || len(pod.InitContainers) != 0 || len(pod.Containers) != 1 {
		t.Fatalf("want one container and no volume, got %d init, %d containers, %d volumes",
			len(pod.InitContainers), len(pod.Containers), len(pod.Volumes))
	}
	c := pod.Containers[0]
	if c.Name != preflightContainerName || c.Image != "op:img" || !slices.Equal(c.Command, []string{operatorBinary}) {
		t.Errorf("container %s %s %v", c.Name, c.Image, c.Command)
	}
	want := []string{"restore-preflight", "--key", key, "--suffix", sd.Spec.Suffix, "--bucket", "b",
		"--endpoint", "http://s3:7070", "--region", "us-east-1", "--insecure-tls"}
	if !slices.Equal(c.Args, want) {
		t.Errorf("args\n got %q\nwant %q", c.Args, want)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name == "s3" {
			env[e.Name] = e.ValueFrom.SecretKeyRef.Key
		}
	}
	if env["AWS_ACCESS_KEY_ID"] != "access-key-id" || env["AWS_SECRET_ACCESS_KEY"] != "secret-access-key" {
		t.Errorf("credentials env %v", c.Env)
	}
	if pod.RestartPolicy != corev1.RestartPolicyNever || pod.SecurityContext == nil {
		t.Errorf("restartPolicy %s, securityContext %v", pod.RestartPolicy, pod.SecurityContext)
	}
}
