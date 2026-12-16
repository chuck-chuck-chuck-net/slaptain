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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-014 amendment 2026-12-14, decision 1: a backup is a set. The Job cuts
// the dump into parts as slapcat writes it (the cutter is the operator binary,
// copied into the Job by an init container), uploads each part with one
// request and the manifest last.

func setBackupFixture(st ldapv1alpha1.S3StorageSpec) (*ldapv1alpha1.SlapdBackup, *ldapv1alpha1.SlapdDatabase, *ldapv1alpha1.SlapdCluster) {
	sb := &ldapv1alpha1.SlapdBackup{
		Name: "bk", Namespace: "ns",
		Spec: ldapv1alpha1.SlapdBackupSpec{DatabaseRef: testDBName, Storage: st},
	}
	sb.CreationTimestamp = metav1.NewTime(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	sd := &ldapv1alpha1.SlapdDatabase{
		Name: testDBName, Namespace: "ns",
		Spec: ldapv1alpha1.SlapdDatabaseSpec{Suffix: testSuffix},
	}
	sc := &ldapv1alpha1.SlapdCluster{Name: testClusterName, Namespace: "ns"}
	return sb, sd, sc
}

func containerByName(cs []corev1.Container, name string) *corev1.Container {
	for i := range cs {
		if cs[i].Name == name {
			return &cs[i]
		}
	}
	return nil
}

func TestBackupManifestKey(t *testing.T) {
	sb, sd, sc := setBackupFixture(ldapv1alpha1.S3StorageSpec{Bucket: "b", Prefix: "/p/"})
	want := "p/" + testClusterName + "/" + testDBName + "/20261215T100000Z/manifest.json"
	if got := backupManifestKey(sb, sc, sd); got != want {
		t.Fatalf("backupManifestKey = %q, want %q", got, want)
	}
}

func TestBackupPartSize(t *testing.T) {
	q := func(s string) *resource.Quantity { v := resource.MustParse(s); return &v }
	cases := []struct {
		in      *resource.Quantity
		want    int64
		wantErr bool
	}{
		{nil, 1 << 30, false},
		{q("4Ki"), 4096, false},
		{q("1Ki"), 1024, false},
		{q("512"), 0, true},
		{q("0"), 0, true},
	}
	for _, tc := range cases {
		got, err := backupPartSize(ldapv1alpha1.S3StorageSpec{PartSize: tc.in})
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("backupPartSize(%v) = %d, %v; want %d, err=%v", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestBackupJobWritesASet(t *testing.T) {
	limit := resource.MustParse("2Gi")
	part := resource.MustParse("4Ki")
	sb, sd, sc := setBackupFixture(ldapv1alpha1.S3StorageSpec{
		Bucket: "b", CredentialsSecretName: "s3", PartSize: &part, StagingSizeLimit: &limit,
	})
	key := backupManifestKey(sb, sc, sd)
	job := buildBackupJob(sb, sd, sc, "init:img", "operator:img", key, []string{"a", "b"})
	spec := job.Spec.Template.Spec

	names := make([]string, 0, len(spec.InitContainers))
	for _, c := range spec.InitContainers {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"tools", "slapcat"}) {
		t.Fatalf("init containers %v, want [tools slapcat]: the cutter must be in place before slapcat runs", names)
	}
	tools := spec.InitContainers[0]
	if tools.Image != "operator:img" || !slices.Contains(tools.Args, "copy-binary") {
		t.Errorf("tools container %s %v does not copy the operator binary", tools.Image, tools.Args)
	}

	cut := strings.Join(spec.InitContainers[1].Command, " ")
	for _, want := range []string{
		"| /tools/manager backup-cut", "--part-size 4096", "--dir /staging",
		"--cluster " + testClusterName, "--database " + testDBName, "--databases a,b",
		"--source-pod " + testClusterName + "-0", "--timestamp 2026-12-15T10:00:00Z",
	} {
		if !strings.Contains(cut, want) {
			t.Errorf("slapcat command lacks %q:\n%s", want, cut)
		}
	}
	if strings.Contains(cut, "gzip -c") {
		t.Errorf("slapcat command still gzips the dump into one object:\n%s", cut)
	}

	up := containerByName(spec.Containers, "upload")
	if up == nil {
		t.Fatal("no upload container")
	}
	args := strings.Join(up.Args, " ")
	if !strings.Contains(args, "--set-prefix "+strings.TrimSuffix(key, "manifest.json")) {
		t.Errorf("upload args %q do not name the set prefix", args)
	}
	if strings.Contains(args, "--key") || strings.Contains(args, "--file") {
		t.Errorf("upload args %q still upload one object", args)
	}

	for _, v := range spec.Volumes {
		if v.Name == volumeStaging {
			if v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.Cmp(limit) != 0 {
				t.Errorf("staging emptyDir %+v, want sizeLimit 2Gi", v.EmptyDir)
			}
		}
	}
}

func TestBackupJobDefaults(t *testing.T) {
	sb, sd, sc := setBackupFixture(ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSecretName: "s3"})
	job := buildBackupJob(sb, sd, sc, "init:img", "operator:img", backupManifestKey(sb, sc, sd), []string{testDBName})
	spec := job.Spec.Template.Spec
	if cut := strings.Join(spec.InitContainers[len(spec.InitContainers)-1].Command, " "); !strings.Contains(cut, "--part-size 1073741824") {
		t.Errorf("unset partSize should cut 1Gi parts:\n%s", cut)
	}
	for _, v := range spec.Volumes {
		if v.Name == volumeStaging && v.EmptyDir != nil && v.EmptyDir.SizeLimit != nil {
			t.Errorf("unset stagingSizeLimit should leave the emptyDir unbounded, got %v", v.EmptyDir.SizeLimit)
		}
	}
}

func TestRestoreJobStagingLimit(t *testing.T) {
	limit := resource.MustParse("3Gi")
	_, sd, sc := setBackupFixture(ldapv1alpha1.S3StorageSpec{})
	sc.Status.Restore = &ldapv1alpha1.SlapdClusterRestoreStatus{ID: "abc"}
	job := buildRestoreJob(sc, sd, ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSecretName: "s3", StagingSizeLimit: &limit},
		"p/c/d/T/manifest.json", "init:img", "op:img", restorePodTarget{jobName: "j", dataPVC: "d", configPVC: "c", loadData: true})
	found := false
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.Name == volumeStaging {
			found = true
			if v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.Cmp(limit) != 0 {
				t.Errorf("restore staging emptyDir %+v, want sizeLimit 3Gi", v.EmptyDir)
			}
		}
	}
	if !found {
		t.Fatal("restore Job has no staging volume")
	}
}

// The live contextCSN recorded before the Job exists is the floor under the
// manifest's position (the cutter merges it per serverID): it is the only
// record of a delete since syncprov's last checkpoint. It travels in the
// environment; without a record the Job carries no floor at all.
func TestBackupJobCarriesTheRecordedSourceCSNAsFloor(t *testing.T) {
	sb, sd, sc := setBackupFixture(ldapv1alpha1.S3StorageSpec{Bucket: "b"})
	sb.Status.SourceContextCSN = []string{
		"20261216074315.129215Z#000000#001#000000",
		"20261216070000.000000Z#000000#002#000000",
	}
	job := buildBackupJob(sb, sd, sc, "init:x", "op:x", "k/manifest.json", []string{testDBName})
	cut := containerByName(job.Spec.Template.Spec.Containers, "slapcat")
	if cut == nil {
		cut = containerByName(job.Spec.Template.Spec.InitContainers, "slapcat")
	}
	if cut == nil {
		t.Fatal("no slapcat container")
	}
	var floor string
	for _, e := range cut.Env {
		if e.Name == "FLOOR_CSN" {
			floor = e.Value
		}
	}
	if want := strings.Join(sb.Status.SourceContextCSN, ","); floor != want {
		t.Errorf("FLOOR_CSN = %q, want %q", floor, want)
	}
	if script := strings.Join(cut.Command, " "); !strings.Contains(script, `--floor-csn "$FLOOR_CSN"`) {
		t.Errorf("the cutter is not given the floor:\n%s", script)
	}

	sb.Status.SourceContextCSN = nil
	job = buildBackupJob(sb, sd, sc, "init:x", "op:x", "k/manifest.json", []string{testDBName})
	cut = containerByName(job.Spec.Template.Spec.Containers, "slapcat")
	if cut == nil {
		cut = containerByName(job.Spec.Template.Spec.InitContainers, "slapcat")
	}
	if script := strings.Join(cut.Command, " "); strings.Contains(script, "--floor-csn") ||
		slices.ContainsFunc(cut.Env, func(e corev1.EnvVar) bool { return e.Name == "FLOOR_CSN" }) {
		t.Errorf("a backup without a recorded source CSN must carry no floor:\n%s\n%v", script, cut.Env)
	}
}
