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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-059 decision 3: every release that does not raise the data-plane epoch
// renders byte-identical pod templates. The goldens are keyed by epoch —
// testdata/podtemplate/epoch-<N>/<case>-<readwrite|readonly>.json — so the
// only way to change a rendered template is to raise dataPlaneEpoch, which
// points this test at a directory that does not exist yet, and regenerate:
//
//	go test ./internal/controller -run TestPodTemplateGoldens -update-pod-template-golden
//
// The update flag writes missing files only. It refuses to rewrite a file
// that exists with different content: changing a released epoch's template
// would roll every defaulted cluster without the epoch saying so. (Correcting
// an epoch that has not been released is deleting its directory on purpose.)
// Older epochs' directories may be deleted; nothing reads them.
func TestPodTemplateGoldens(t *testing.T) {
	dir := podTemplateGoldenDir(dataPlaneEpoch)
	for _, gc := range podTemplateGoldenCases() {
		for _, readOnly := range []bool{false, true} {
			if readOnly && gc.cluster().Spec.ReadReplicas == 0 {
				continue
			}
			path := filepath.Join(dir, podTemplateGoldenFile(gc.name, readOnly))
			got := marshalTemplate(t, goldenReconciler().specWithFreshImages(gc.cluster(), readOnly).Template)
			if err := checkPodTemplateGolden(path, got, *updatePodTemplateGolden); err != nil {
				t.Error(err)
			}
		}
	}
}

type podTemplateGoldenCase struct {
	name    string
	cluster func() *ldapv1alpha1.SlapdCluster
}

// podTemplateGoldenCases is the fixed set of clusters the goldens are rendered
// for. Adding a case adds files to the current epoch; it does not need a raise.
func podTemplateGoldenCases() []podTemplateGoldenCase {
	minimal := func() *ldapv1alpha1.SlapdCluster {
		sc := &ldapv1alpha1.SlapdCluster{}
		sc.Name = goldenClusterName
		sc.Namespace = goldenNamespace
		return sc
	}
	return []podTemplateGoldenCase{
		{"defaults", minimal},
		{"tls-enabled", func() *ldapv1alpha1.SlapdCluster {
			sc := minimal()
			sc.Spec.LDAP.TLS.Enabled = true
			sc.Spec.LDAP.TLS.SecretName = goldenTLSSecret
			return sc
		}},
		{"read-replicas", func() *ldapv1alpha1.SlapdCluster {
			sc := minimal()
			sc.Spec.Replicas = 3
			sc.Spec.ReadReplicas = 2
			sc.Spec.Replication.Enabled = true
			return sc
		}},
		{"select-slaptain", func() *ldapv1alpha1.SlapdCluster {
			sc := minimal()
			sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{Flavour: flavourSlaptain}
			return sc
		}},
		{"explicit-tag", func() *ldapv1alpha1.SlapdCluster {
			sc := minimal()
			sc.Spec.Images.Slapd.Tag = "8.8.8"
			sc.Spec.Images.Init.Tag = "8.8.8"
			return sc
		}},
		// Every optional branch of the template at once (goldenCluster), and
		// the same with the exporter sidecar, whose compiled-in default
		// release is part of the template too.
		{podTemplateGoldenFull, goldenCluster},
		{"monitoring", func() *ldapv1alpha1.SlapdCluster {
			sc := goldenCluster()
			sc.Spec.Monitoring.Enabled = new(true)
			return sc
		}},
	}
}

// podTemplateGoldenFull is the case rendered from goldenCluster(), which the
// monitoring-off check in exporter_sidecar_test.go also compares against.
const podTemplateGoldenFull = "full"

func podTemplateGoldenDir(epoch int) string {
	return filepath.Join("testdata", "podtemplate", fmt.Sprintf("epoch-%d", epoch))
}

func podTemplateGoldenFile(name string, readOnly bool) string {
	if readOnly {
		return name + "-readonly.json"
	}
	return name + "-readwrite.json"
}

// checkPodTemplateGolden compares got with the golden at path. With update
// set it writes a MISSING golden; an existing one is never rewritten.
func checkPodTemplateGolden(path string, got []byte, update bool) error {
	want, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && update:
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, got, 0o644)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s is missing: dataPlaneEpoch is %d and this epoch has no golden for this case; "+
			"regenerate with -update-pod-template-golden", path, dataPlaneEpoch)
	case err != nil:
		return err
	case !bytes.Equal(got, want):
		return fmt.Errorf("the rendered pod template differs from %s. A template change rolls every "+
			"cluster, so it ships only with a raise of dataPlaneEpoch (ADR-059) and an UPGRADING.md "+
			"entry; then regenerate with -update-pod-template-golden.\n--- got ---\n%s", path, got)
	}
	return nil
}
