/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

var updateStoreJobGolden = flag.Bool("update-store-job-golden", false,
	"write missing testdata/storejobs goldens (never rewrites an existing one)")

// The Jobs that talk to the store, rendered from a storage that sets none of
// the credential-source, identity, addressing or encryption fields (ADR-014
// amendment 2026-12-14, decisions 4 and 5): unset must render exactly the Jobs
// of the release before those fields existed. The goldens were written from
// that tree; nothing regenerates an existing one.
//
//	go test ./internal/controller -run TestStoreJobGoldens -update-store-job-golden
func TestStoreJobGoldens(t *testing.T) {
	for name, job := range storeJobGoldenCases() {
		raw, err := json.MarshalIndent(job, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("testdata", "storejobs", name+".json")
		if err := checkStoreJobGolden(path, append(raw, '\n'), *updateStoreJobGolden); err != nil {
			t.Error(err)
		}
	}
}

func checkStoreJobGolden(path string, got []byte, update bool) error {
	want, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && update:
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, got, 0o644)
	case err != nil:
		return err
	case !bytes.Equal(got, want):
		return fmt.Errorf("the store Job rendered from an unset credential, identity, addressing and "+
			"encryption config differs from %s, which the release before those fields rendered "+
			"(ADR-014 amendment 2026-12-14: unset is byte-identical)\n--- got ---\n%s", path, got)
	}
	return nil
}

// storeJobGoldenStorage sets every storage field that existed before decisions
// 4 and 5, and none of theirs.
func storeJobGoldenStorage() ldapv1alpha1.S3StorageSpec {
	return ldapv1alpha1.S3StorageSpec{
		Bucket:                "golden-bucket",
		Prefix:                "backups",
		Endpoint:              testS3Endpoint,
		Region:                "region-1",
		CredentialsSecretName: "s3-credentials",
		InsecureTLS:           true,
	}
}

func storeJobGoldenCases() map[string]*batchv1.Job {
	st := storeJobGoldenStorage()
	sb, sd, sc := setBackupFixture(st)
	sc.Spec.Replicas = 2
	sc.Spec.Replication.Enabled = true
	sc.Status.Restore = &ldapv1alpha1.SlapdClusterRestoreStatus{ID: "r1"}

	ssb := &ldapv1alpha1.SlapdScheduledBackup{Name: testScheduleName, Namespace: "ns"}
	expired := sb.DeepCopy()
	expired.Status.Path = testManifestKey
	expired.CreationTimestamp = metav1.NewTime(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))

	rw := restorePodTarget{jobName: jobRestoreRW, dataPVC: "data-x-0", configPVC: "config-x-0",
		accesslogPVC: "accesslog-x-0", loadData: true}
	ro := restorePodTarget{jobName: "restore-ro", dataPVC: "data-x-readonly-0"}

	return map[string]*batchv1.Job{
		jobBackup: buildBackupJob(sb, sd, sc, "init:img", "op:img",
			backupManifestKey(sb, sc, sd), []string{testDBName}),
		jobPreflight: buildPreflightJob(sc, sd, st, testManifestKey, "op:img"),
		jobRestoreRW: buildRestoreJob(sc, sd, st, testManifestKey, "init:img", "op:img", rw),
		"restore-ro": buildRestoreJob(sc, sd, st, testManifestKey, "init:img", "op:img", ro),
		"prune":      buildPruneJob(ssb, expired, sc, "op:img"),
	}
}
