/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"strconv"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-059 through the controllers, on a fake API server: an operator upgrade
// (a new default tag, same epoch) leaves both StatefulSets and the Jobs on the
// images the cluster runs; a user's selector change and a StatefulSet below
// the epoch resolve fresh. The record is on the StatefulSet object, never the
// pod template.
func TestOperatorUpgradeKeepsTheClusterImages(t *testing.T) {
	ctx := context.Background()
	s := ridScheme(t)
	c := fake.NewClientBuilder().WithScheme(s).Build()
	sc := labelsTestCluster() // replicated, readReplicas: 2, spec.images unset

	const (
		v1Slapd = "registry.example/slaptain/slapd:1.2.3"
		v1Init  = "registry.example/slaptain/slapd-init:1.2.3"
		v2Slapd = "registry.example/slaptain/slapd:1.2.4"
		v2Init  = "registry.example/slaptain/slapd-init:1.2.4"
	)
	operator := func(tag string) *SlapdClusterReconciler {
		return &SlapdClusterReconciler{Client: c, Scheme: s, ClusterDomain: testClusterDomain,
			DefaultImageTag: tag, OperatorImage: "registry.example/slaptain/operator:" + tag}
	}
	reconcile := func(r *SlapdClusterReconciler) {
		t.Helper()
		if err := r.reconcileStatefulSet(ctx, sc); err != nil {
			t.Fatalf("reconcileStatefulSet: %v", err)
		}
		if err := r.reconcileReadOnlyStatefulSet(ctx, sc); err != nil {
			t.Fatalf("reconcileReadOnlyStatefulSet: %v", err)
		}
	}
	expect := func(step, slapd, init, sel string) {
		t.Helper()
		for _, name := range []string{sc.Name, sc.Name + "-readonly"} {
			sts := &appsv1.StatefulSet{}
			if err := c.Get(ctx, client.ObjectKey{Name: name, Namespace: sc.Namespace}, sts); err != nil {
				t.Fatalf("%s: get %s: %v", step, name, err)
			}
			got := imageRecordFrom(sts)
			want := imageRecord{Images: dataPlaneImages{Slapd: slapd, Init: init}, Epoch: dataPlaneEpoch, Input: sel}
			if *got != want {
				t.Errorf("%s: StatefulSet %s records %+v, want %+v", step, name, *got, want)
			}
			for _, k := range []string{annotationDataPlaneEpoch, annotationImagesInput} {
				if _, onTemplate := sts.Spec.Template.Annotations[k]; onTemplate {
					t.Errorf("%s: %s carries %s on its POD TEMPLATE; writing it would roll pods", step, name, k)
				}
			}
		}
	}

	reconcile(operator("1.2.3"))
	expect("create", v1Slapd, v1Init, "select=lmdb1.0/pure,slapd=,init=")

	upgraded := operator("1.2.4")
	reconcile(upgraded)
	expect("operator upgrade, same epoch", v1Slapd, v1Init, "select=lmdb1.0/pure,slapd=,init=")

	// The Jobs that mount the cluster's volumes run what the cluster runs.
	dbr := &SlapdDatabaseReconciler{Client: c, Scheme: s, ClusterDomain: testClusterDomain,
		DefaultImageTag: "1.2.4", OperatorImage: upgraded.OperatorImage}
	job, err := dbr.buildDirJob(ctx, sc, sc.Name+"-0", "slapd-0-mkdir-x", []string{"/data/db"}, false)
	if err != nil {
		t.Fatalf("buildDirJob: %v", err)
	}
	if got := job.Spec.Template.Spec.Containers[0].Image; got != v1Init {
		t.Errorf("mkdir Job after the upgrade runs %q, want the cluster's %q", got, v1Init)
	}

	// The user changes the selector: their edit takes effect, at this
	// operator's tag.
	sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{Flavour: flavourSlaptain}
	reconcile(upgraded)
	expect("selector edit", v2Slapd+tagSuffixSlaptain27, v2Init+tagSuffixSlaptain27, "select=lmdb1.0/slaptain,slapd=,init=")
	sc.Spec.Images.Select = nil

	reconcile(upgraded)
	expect("selector edit reverted", v2Slapd, v2Init, "select=lmdb1.0/pure,slapd=,init=")

	// A StatefulSet below the epoch (here: one written before ADR-059, with
	// no record) is rolled to the operator's defaults, once.
	reconcile(operator("1.2.3"))
	expect("downgrade at the same epoch keeps 1.2.4", v2Slapd, v2Init, "select=lmdb1.0/pure,slapd=,init=")
	setEpochAnnotation(t, c, sc, dataPlaneEpoch-1)
	reconcile(operator("1.2.3"))
	expect("below the epoch", v1Slapd, v1Init, "select=lmdb1.0/pure,slapd=,init=")

	// A mirror registry (repositories only) is the user's edit once, and then
	// survives operator upgrades like any defaulted cluster.
	sc.Spec.Images.Slapd.Repository = "mirror.example/slapd"
	sc.Spec.Images.Init.Repository = "mirror.example/slapd-init"
	const mirrorInput = "select=lmdb1.0/pure,slapd=mirror.example/slapd,init=mirror.example/slapd-init"
	reconcile(operator("1.2.3"))
	expect("repository set", "mirror.example/slapd:1.2.3", "mirror.example/slapd-init:1.2.3", mirrorInput)
	reconcile(upgraded)
	expect("operator upgrade with a mirror", "mirror.example/slapd:1.2.3", "mirror.example/slapd-init:1.2.3", mirrorInput)
}

func setEpochAnnotation(t *testing.T, c client.Client, sc *ldapv1alpha1.SlapdCluster, epoch int) {
	t.Helper()
	ctx := context.Background()
	sts := &appsv1.StatefulSet{}
	if err := c.Get(ctx, client.ObjectKey{Name: sc.Name, Namespace: sc.Namespace}, sts); err != nil {
		t.Fatal(err)
	}
	sts.Annotations[annotationDataPlaneEpoch] = strconv.Itoa(epoch)
	if err := c.Update(ctx, sts); err != nil {
		t.Fatal(err)
	}
}
