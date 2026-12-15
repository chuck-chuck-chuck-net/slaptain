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
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

const (
	testS3Endpoint  = "http://s3:7070"
	testManifestKey = "p/c/d/T/manifest.json"
)

func uploadTestPod(owner types.UID, msg string) corev1.Pod {
	p := corev1.Pod{Name: "b-backup-x", Namespace: "ns",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "b-backup", UID: owner}}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: uploadContainerName,
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: msg}}}}
	return p
}

// A finished backup's size comes from its Job's report, never from the store.
func TestUploadReport(t *testing.T) {
	const key = testManifestKey
	good := backup.UploadResult{ManifestKey: key, SizeBytes: 1024, Parts: 2, Entries: 7}
	job := &batchv1.Job{Name: "b-backup", Namespace: "ns", UID: "job-uid"}
	cases := []struct {
		name    string
		pods    []corev1.Pod
		want    backup.UploadResult
		wantErr bool
	}{
		{"the Job's report", []corev1.Pod{uploadTestPod("job-uid", good.Encode())}, good, false},
		{"no pod", nil, backup.UploadResult{}, true},
		{"a pod of another Job", []corev1.Pod{uploadTestPod("other", good.Encode())}, backup.UploadResult{}, true},
		{"unreadable", []corev1.Pod{uploadTestPod("job-uid", "Error: x")}, backup.UploadResult{}, true},
		{"another key", []corev1.Pod{uploadTestPod("job-uid",
			backup.UploadResult{ManifestKey: "p/c/d/U/manifest.json", SizeBytes: 1, Parts: 1}.Encode())}, backup.UploadResult{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := uploadReport(job, tc.pods, key)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestPruneStep(t *testing.T) {
	withPath := &ldapv1alpha1.SlapdBackup{Name: "b"}
	withPath.Status.Path = testManifestKey
	noPath := &ldapv1alpha1.SlapdBackup{Name: "b"}
	job := func(cond batchv1.JobConditionType, deleting bool) *batchv1.Job {
		j := &batchv1.Job{Name: "b-prune"}
		if cond != "" {
			j.Status.Conditions = []batchv1.JobCondition{{Type: cond, Status: corev1.ConditionTrue}}
		}
		if deleting {
			j.DeletionTimestamp = &metav1.Time{}
		}
		return j
	}
	cases := []struct {
		name string
		sb   *ldapv1alpha1.SlapdBackup
		job  *batchv1.Job
		want pruneAction
	}{
		{"nothing in the store", noPath, nil, pruneDeleteRecord},
		{"no Job yet", withPath, nil, pruneStartJob},
		{"Job running", withPath, job("", false), pruneWait},
		{"Job done: the store is clean", withPath, job(batchv1.JobComplete, false), pruneDeleteRecord},
		{"Job failed", withPath, job(batchv1.JobFailed, false), pruneRetry},
		{"a failed Job being reaped", withPath, job(batchv1.JobFailed, true), pruneWait},
		{"a completed Job being reaped", withPath, job(batchv1.JobComplete, true), pruneWait},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pruneStep(tc.sb, tc.job); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBuildPruneJob(t *testing.T) {
	ssb := &ldapv1alpha1.SlapdScheduledBackup{Name: "nightly", Namespace: "ns"}
	sb := &ldapv1alpha1.SlapdBackup{Name: "nightly-1765800000", Namespace: "ns"}
	sb.Spec.Storage = ldapv1alpha1.S3StorageSpec{Bucket: "b", Endpoint: testS3Endpoint, CredentialsSecretName: "s3"}
	sb.Status.Path = testManifestKey
	job := buildPruneJob(ssb, sb, nil, "op:img")
	if job.Name != "nightly-1765800000-prune" || job.Namespace != "ns" {
		t.Errorf("Job %s/%s", job.Namespace, job.Name)
	}
	if job.Spec.TTLSecondsAfterFinished == nil || job.Spec.BackoffLimit == nil {
		t.Error("no TTL backstop or backoff limit")
	}
	pod := job.Spec.Template.Spec
	if len(pod.Containers) != 1 || len(pod.Volumes) != 0 || pod.SecurityContext == nil ||
		pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatalf("pod spec %+v", pod)
	}
	c := pod.Containers[0]
	want := []string{"backup-delete", "--key", sb.Status.Path, "--bucket", "b", "--endpoint", testS3Endpoint}
	if c.Image != "op:img" || !slices.Equal(c.Command, []string{operatorBinary}) || !slices.Equal(c.Args, want) {
		t.Errorf("container %s %v %q", c.Image, c.Command, c.Args)
	}
	if len(c.Env) != 2 || c.Env[0].ValueFrom.SecretKeyRef.Name != "s3" {
		t.Errorf("credentials env %v", c.Env)
	}
}
