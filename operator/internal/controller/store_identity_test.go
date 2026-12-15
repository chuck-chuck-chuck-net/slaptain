/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"maps"
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

const (
	srcAWS             = backup.CredentialsAWS
	srcHuawei          = backup.CredentialsHuaweiCCEPodIdentity
	srcSecret          = backup.CredentialsSecret
	sseKMS             = backup.SSEKMS
	addrVirtual        = backup.AddressingVirtual
	argBucket          = "--bucket"
	jobBackup          = "backup"
	jobPreflight       = "preflight"
	jobRestoreRW       = "restore-rw"
	testScheduleName   = "nightly"
	labelOther         = "other"
	labelMine          = "mine"
	testServiceAccount = "ldap-backup"
)

// ADR-014 amendment 2026-12-14, decisions 4 and 5: every Job that talks to the
// store takes the storage's credential source, ServiceAccount, pod labels and
// annotations, addressing and encryption. The goldens (store_jobs_golden_test)
// pin the unset case; these pin the set one.

func storeJobsFor(st ldapv1alpha1.S3StorageSpec) map[string]*batchv1.Job {
	sb, sd, sc := setBackupFixture(st)
	sc.Status.Restore = &ldapv1alpha1.SlapdClusterRestoreStatus{ID: "r1"}
	ssb := &ldapv1alpha1.SlapdScheduledBackup{Name: testScheduleName, Namespace: "ns"}
	expired := sb.DeepCopy()
	expired.Status.Path = testManifestKey
	rw := restorePodTarget{jobName: jobRestoreRW, dataPVC: "d", configPVC: "c", loadData: true}
	return map[string]*batchv1.Job{
		jobBackup:    buildBackupJob(sb, sd, sc, "init:img", "op:img", backupManifestKey(sb, sc, sd), []string{testDBName}),
		jobPreflight: buildPreflightJob(sc, sd, st, testManifestKey, "op:img"),
		jobRestoreRW: buildRestoreJob(sc, sd, st, testManifestKey, "init:img", "op:img", rw),
		"prune":      buildPruneJob(ssb, expired, sc, "op:img"),
	}
}

// storeContainer is the container of a store Job that talks to the store.
func storeContainer(t *testing.T, name string, job *batchv1.Job) corev1.Container {
	t.Helper()
	ps := job.Spec.Template.Spec
	for _, c := range slices.Concat(ps.InitContainers, ps.Containers) {
		if len(c.Args) > 0 && slices.Contains([]string{"backup-upload", "restore-preflight", "restore-download", "backup-delete"}, c.Args[0]) {
			return c
		}
	}
	t.Fatalf("%s: no container runs a store step", name)
	return corev1.Container{}
}

func TestStoreJobsTakeTheIdentity(t *testing.T) {
	st := ldapv1alpha1.S3StorageSpec{
		Bucket: "b", CredentialsSource: srcHuawei, ServiceAccountName: testServiceAccount,
		PodLabels:      map[string]string{"example.com/injection": "on"},
		PodAnnotations: map[string]string{"example.com/role": "backup-writer"},
	}
	unset := storeJobsFor(ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSecretName: "s3"})
	for name, job := range storeJobsFor(st) {
		t.Run(name, func(t *testing.T) {
			ps := job.Spec.Template.Spec
			if ps.ServiceAccountName != testServiceAccount {
				t.Errorf("serviceAccountName %q, want ldap-backup", ps.ServiceAccountName)
			}
			labels := job.Spec.Template.Labels
			if labels["example.com/injection"] != "on" {
				t.Errorf("pod labels %v lack the user's label", labels)
			}
			// The operator's own pod labels are all still there, unchanged.
			for k, v := range unset[name].Spec.Template.Labels {
				if labels[k] != v {
					t.Errorf("pod label %s = %q, want the operator's %q", k, labels[k], v)
				}
			}
			if job.Spec.Template.Annotations["example.com/role"] != "backup-writer" {
				t.Errorf("pod annotations %v lack the user's annotation", job.Spec.Template.Annotations)
			}
			// The Job object's own labels are the operator's: selection and
			// reaping go by them.
			if !maps.Equal(job.Labels, unset[name].Labels) {
				t.Errorf("Job labels %v, want the operator's %v", job.Labels, unset[name].Labels)
			}
			c := storeContainer(t, name, job)
			if !slices.Contains(c.Args, "--credentials-source") ||
				c.Args[slices.Index(c.Args, "--credentials-source")+1] != srcHuawei {
				t.Errorf("args %v do not pass the credentials source", c.Args)
			}
			for _, e := range c.Env {
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
					t.Errorf("env %s reads a Secret under a pod-identity source", e.Name)
				}
			}
		})
	}
}

// The operator's labels win over the user's, should one get past admission.
func TestStoreJobPodLabelsCannotOverrideTheOperators(t *testing.T) {
	st := ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSecretName: "s3",
		PodLabels: map[string]string{labelManagedBy: "someone-else", LabelCluster: labelOther}}
	for name, job := range storeJobsFor(st) {
		l := job.Spec.Template.Labels
		if l[labelManagedBy] != managedBy || l[LabelCluster] != testClusterName {
			t.Errorf("%s: pod labels %v, want the operator's managed-by and cluster", name, l)
		}
	}
}

func TestStoreJobArgs(t *testing.T) {
	st := ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSource: srcAWS, Addressing: addrVirtual,
		ServerSideEncryption: &ldapv1alpha1.S3ServerSideEncryption{Mode: sseKMS, KMSKeyID: "key/1"}}
	want := []string{argBucket, "b", "--credentials-source", srcAWS, "--addressing", addrVirtual,
		"--sse", sseKMS, "--sse-kms-key-id", "key/1"}
	if got := s3StoreArgs(st); !slices.Equal(got, want) {
		t.Fatalf("s3StoreArgs = %v, want %v", got, want)
	}
	if env := s3CredentialEnv(st); len(env) != 0 {
		t.Fatalf("s3CredentialEnv(aws) = %v, want none: the SDK's chain finds the pod's identity", env)
	}
	secret := ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSource: srcSecret, CredentialsSecretName: "s3"}
	if got := s3StoreArgs(secret); !slices.Equal(got, []string{argBucket, "b"}) {
		t.Fatalf("s3StoreArgs(secret) = %v: the default needs no flag", got)
	}
	if env := s3CredentialEnv(secret); len(env) != 2 {
		t.Fatalf("s3CredentialEnv(secret) = %v, want the two keys", env)
	}
}

// The read-only pods' restore Job only wipes: it never talks to the store, so
// it takes none of the store's identity.
func TestReadOnlyRestoreJobTakesNoStoreIdentity(t *testing.T) {
	st := ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSource: srcAWS, ServiceAccountName: testServiceAccount,
		PodLabels: map[string]string{"example.com/x": "y"}}
	_, sd, sc := setBackupFixture(st)
	sc.Status.Restore = &ldapv1alpha1.SlapdClusterRestoreStatus{ID: "r1"}
	job := buildRestoreJob(sc, sd, st, testManifestKey, "init:img", "op:img", restorePodTarget{jobName: "ro", dataPVC: "d"})
	if job.Spec.Template.Spec.ServiceAccountName != "" || job.Spec.Template.Labels["example.com/x"] != "" {
		t.Fatalf("the wipe-only Job took the store identity: %+v", job.Spec.Template)
	}
}
