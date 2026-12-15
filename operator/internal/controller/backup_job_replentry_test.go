/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"strings"
	"testing"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// TestBackupJobDumpsNoReplicationEntry pins ADR-027 step 4 on the backup path.
// The Job used to slapcat cn=replication,<suffix> separately and stamp its
// password hash onto the S3 object, so a restore could refuse a mismatching
// replication-password. That entry is no longer created, and the identity a
// restored pod replicates as is converged from the Secret rather than restored
// from the dump, so there is nothing left for the stamp to protect.
func TestBackupJobDumpsNoReplicationEntry(t *testing.T) {
	job := buildBackupJob(
		&ldapv1alpha1.SlapdBackup{
			Name: "bk", Namespace: "ns",
			Spec: ldapv1alpha1.SlapdBackupSpec{
				DatabaseRef: testDBName,
				Storage:     ldapv1alpha1.S3StorageSpec{Bucket: "b", CredentialsSecretName: "s3"},
			},
		},
		&ldapv1alpha1.SlapdDatabase{
			Name: testDBName, Namespace: "ns",
			Spec: ldapv1alpha1.SlapdDatabaseSpec{Suffix: testSuffix},
		},
		&ldapv1alpha1.SlapdCluster{Name: testClusterName, Namespace: "ns"},
		"init:img", "operator:img", "key", nil,
	)
	spec := job.Spec.Template.Spec
	for _, c := range append(spec.InitContainers, spec.Containers...) {
		cmd := strings.Join(append(append([]string{}, c.Command...), c.Args...), " ")
		if strings.Contains(cmd, "cn=replication") {
			t.Errorf("container %s still dumps cn=replication: %s", c.Name, cmd)
		}
		if strings.Contains(cmd, "--repl-entry") {
			t.Errorf("container %s still stamps a replication hash: %s", c.Name, cmd)
		}
	}
}
