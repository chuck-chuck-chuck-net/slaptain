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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-059 decision 1: with spec.images unset, the cluster's read-write
// StatefulSet is the record of the images it runs; the operator's defaults
// replace them only when the StatefulSet is below the operator's data-plane
// epoch. A user's edit of spec.images — a pin, or a selector change — always
// takes effect.
//
// The literals below are spelled out rather than derived from the resolver, so
// a change to the resolver cannot move both sides of an assertion together.
func TestDecideDataPlaneImages(t *testing.T) {
	const (
		opImage = "registry.example/slaptain/operator:2.0.0"
		opTag   = "2.0.0"
		epoch   = 3

		defSlapd = "registry.example/slaptain/slapd:2.0.0"
		defInit  = "registry.example/slaptain/slapd-init:2.0.0"
		patSlapd = "registry.example/slaptain/slapd:2.0.0-ol2.7.2-slaptain"
		patInit  = "registry.example/slaptain/slapd-init:2.0.0-ol2.7.2-slaptain"
		oldSlapd = "registry.example/slaptain/slapd:1.0.0"
		oldInit  = "registry.example/slaptain/slapd-init:1.0.0"
		pinTag   = "9.9.1"
		pinSlapd = "registry.example/slaptain/slapd:" + pinTag

		mirSlapd = "mirror.example/slapd:2.0.0"
		mirInit  = "mirror.example/slapd-init:2.0.0"

		// The recorded input: the normalised selector and the repositories
		// as written in spec.
		inPure     = "select=lmdb1.0/pure,slapd=,init="
		inSlaptain = "select=lmdb1.0/slaptain,slapd=,init="
		inMirror   = "select=lmdb1.0/pure,slapd=mirror.example/slapd,init=mirror.example/slapd-init"
		inMirror2  = "select=lmdb1.0/pure,slapd=mirror2.example/slapd,init=mirror2.example/slapd-init"
	)
	running := dataPlaneImages{Slapd: oldSlapd, Init: oldInit}
	defaults := dataPlaneImages{Slapd: defSlapd, Init: defInit}

	unset := func(*ldapv1alpha1.SlapdCluster) {}
	patched := func(sc *ldapv1alpha1.SlapdCluster) {
		sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{Flavour: flavourSlaptain}
	}
	mirrored := func(prefix string) func(*ldapv1alpha1.SlapdCluster) {
		return func(sc *ldapv1alpha1.SlapdCluster) {
			sc.Spec.Images.Slapd.Repository = prefix + "/slapd"
			sc.Spec.Images.Init.Repository = prefix + "/slapd-init"
		}
	}
	mirRunning := dataPlaneImages{Slapd: "mirror.example/slapd:1.0.0", Init: "mirror.example/slapd-init:1.0.0"}

	cases := []struct {
		name string
		spec func(*ldapv1alpha1.SlapdCluster)
		rec  *imageRecord
		want imageDecision
	}{
		{
			name: "no StatefulSet yet: the operator's defaults at its epoch",
			spec: unset, rec: nil,
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
		{
			name: "StatefulSet at the operator's epoch: its images, both of them",
			spec: unset,
			rec:  &imageRecord{Images: running, Epoch: epoch, Input: inPure},
			want: imageDecision{Images: running, Epoch: epoch, Input: inPure},
		},
		{
			name: "StatefulSet below the operator's epoch: the operator's defaults, once",
			spec: unset,
			rec:  &imageRecord{Images: running, Epoch: epoch - 1, Input: inPure},
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
		{
			name: "StatefulSet written before ADR-059 (no annotations): epoch 0, defaults",
			spec: unset,
			rec:  &imageRecord{Images: running},
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
		{
			name: "StatefulSet above the operator's epoch (operator rolled back): kept, epoch kept",
			spec: unset,
			rec:  &imageRecord{Images: running, Epoch: epoch + 2, Input: inPure},
			want: imageDecision{Images: running, Epoch: epoch + 2, Input: inPure},
		},
		{
			name: "a selector spelling the defaults is the same input as no selector",
			spec: func(sc *ldapv1alpha1.SlapdCluster) {
				sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{
					StorageFormat: storageFormatCurrent, Flavour: flavourPure}
			},
			rec:  &imageRecord{Images: running, Epoch: epoch, Input: inPure},
			want: imageDecision{Images: running, Epoch: epoch, Input: inPure},
		},
		{
			name: "the user changed the selector: resolved fresh, at the operator's tag",
			spec: patched,
			rec:  &imageRecord{Images: running, Epoch: epoch, Input: inPure},
			want: imageDecision{Images: dataPlaneImages{Slapd: patSlapd, Init: patInit}, Epoch: epoch, Input: inSlaptain},
		},
		{
			name: "the user changed the selector while the operator is rolled back: the edit still takes effect",
			spec: patched,
			rec:  &imageRecord{Images: running, Epoch: epoch + 1, Input: inPure},
			want: imageDecision{Images: dataPlaneImages{Slapd: patSlapd, Init: patInit}, Epoch: epoch, Input: inSlaptain},
		},
		{
			name: "selected flavour, unchanged, at the epoch: kept",
			spec: patched,
			rec:  &imageRecord{Images: running, Epoch: epoch, Input: inSlaptain},
			want: imageDecision{Images: running, Epoch: epoch, Input: inSlaptain},
		},
		{
			name: "explicit tag: exactly as today, whatever the StatefulSet records",
			spec: func(sc *ldapv1alpha1.SlapdCluster) {
				sc.Spec.Images.Slapd.Tag = pinTag
				sc.Spec.Images.Init.Tag = pinTag
			},
			rec: &imageRecord{Images: running, Epoch: epoch, Input: ""},
			want: imageDecision{Images: dataPlaneImages{
				Slapd: pinSlapd,
				Init:  "registry.example/slaptain/slapd-init:9.9.1",
			}, Epoch: epoch, Input: ""},
		},
		{
			name: "repository only, no StatefulSet: the spec's repositories at the operator's tag",
			spec: mirrored("mirror.example"), rec: nil,
			want: imageDecision{Images: dataPlaneImages{Slapd: mirSlapd, Init: mirInit}, Epoch: epoch, Input: inMirror},
		},
		{
			name: "repository only (a mirror) survives an operator upgrade: kept",
			spec: mirrored("mirror.example"),
			rec:  &imageRecord{Images: mirRunning, Epoch: epoch, Input: inMirror},
			want: imageDecision{Images: mirRunning, Epoch: epoch, Input: inMirror},
		},
		{
			name: "repository edited: resolved fresh from the new repositories",
			spec: mirrored("mirror2.example"),
			rec:  &imageRecord{Images: mirRunning, Epoch: epoch, Input: inMirror},
			want: imageDecision{Images: dataPlaneImages{
				Slapd: "mirror2.example/slapd:2.0.0",
				Init:  "mirror2.example/slapd-init:2.0.0",
			}, Epoch: epoch, Input: inMirror2},
		},
		{
			name: "repository removed: resolved fresh from the operator's defaults",
			spec: unset,
			rec:  &imageRecord{Images: mirRunning, Epoch: epoch, Input: inMirror},
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
		{
			name: "one repository only: the other image defaults, and the pair is kept together",
			spec: func(sc *ldapv1alpha1.SlapdCluster) {
				sc.Spec.Images.Init.Repository = "mirror.example/slapd-init"
			},
			rec: nil,
			want: imageDecision{Images: dataPlaneImages{Slapd: defSlapd, Init: mirInit}, Epoch: epoch,
				Input: "select=lmdb1.0/pure,slapd=,init=mirror.example/slapd-init"},
		},
		{
			name: "a tag on one image is explicit: resolved from spec, the epoch not consulted",
			spec: func(sc *ldapv1alpha1.SlapdCluster) {
				sc.Spec.Images.Slapd.Tag = pinTag
			},
			rec: &imageRecord{Images: running, Epoch: epoch, Input: inPure},
			want: imageDecision{Images: dataPlaneImages{
				Slapd: pinSlapd,
				Init:  defInit,
			}, Epoch: epoch, Input: ""},
		},
		{
			name: "the user removed the pin: the pinned images are not kept, defaults resolve",
			spec: unset,
			rec: &imageRecord{Images: dataPlaneImages{
				Slapd: pinSlapd,
				Init:  "registry.example/slaptain/slapd-init:9.9.1",
			}, Epoch: epoch, Input: ""},
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
		{
			name: "a StatefulSet missing a container image is no record: defaults",
			spec: unset,
			rec:  &imageRecord{Images: dataPlaneImages{Slapd: oldSlapd}, Epoch: epoch, Input: inPure},
			want: imageDecision{Images: defaults, Epoch: epoch, Input: inPure},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := &ldapv1alpha1.SlapdCluster{}
			tc.spec(sc)
			got, err := decideDataPlaneImages(sc, opImage, opTag, tc.rec, epoch)
			if err != nil {
				t.Fatalf("decideDataPlaneImages: %v", err)
			}
			if got != tc.want {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// The record is read off the StatefulSet by container NAME, and the
// annotations by their literal keys: an annotation key that drifted would make
// every StatefulSet read as epoch 0 and roll every cluster on every upgrade.
func TestImageRecordFrom(t *testing.T) {
	sts := &appsv1.StatefulSet{}
	sts.Annotations = map[string]string{
		"ldap.chuck-chuck-chuck.net/data-plane-epoch": "7",
		"ldap.chuck-chuck-chuck.net/images-input":     "select=lmdb0.9/pure,slapd=,init=",
	}
	sts.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: initContainerName, Image: "i:1"}}
	sts.Spec.Template.Spec.Containers = []corev1.Container{
		{Name: "slapd-exporter", Image: "e:1"}, {Name: slapdContainerName, Image: "s:1"}}
	want := imageRecord{Images: dataPlaneImages{Slapd: "s:1", Init: "i:1"}, Epoch: 7, Input: "select=lmdb0.9/pure,slapd=,init="}
	if got := imageRecordFrom(sts); *got != want {
		t.Errorf("got %+v, want %+v", *got, want)
	}

	sts.Annotations["ldap.chuck-chuck-chuck.net/data-plane-epoch"] = "seven"
	if got := imageRecordFrom(sts); got.Epoch != 0 {
		t.Errorf("an unparseable epoch reads as %d, want 0", got.Epoch)
	}

	d := imageDecision{Epoch: 1}
	if got := d.annotations(); len(got) != 1 || got["ldap.chuck-chuck-chuck.net/data-plane-epoch"] != "1" {
		t.Errorf("explicit images: annotations %v, want only the epoch", got)
	}
}

// An unresolvable selector is refused (ADR-024): no record makes a guessed
// build acceptable.
func TestDecideDataPlaneImagesRefusesAnUnknownSelector(t *testing.T) {
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Spec.Images.Select = &ldapv1alpha1.SlapdImageSelector{StorageFormat: "lmdb9"}
	rec := &imageRecord{Images: dataPlaneImages{Slapd: "a:1", Init: "b:1"}, Epoch: 1, Input: "select=lmdb9/pure,slapd=,init="}
	_, err := decideDataPlaneImages(sc, "", "", rec, 1)
	if err == nil || !strings.Contains(err.Error(), "storageFormat") {
		t.Fatalf("want a storageFormat error, got %v", err)
	}
}

// specWithFreshImages renders the StatefulSet spec a cluster with no
// StatefulSet yet would get: the images resolved from spec and the operator's
// defaults, as the operator resolves them on first create.
func (r *SlapdClusterReconciler) specWithFreshImages(sc *ldapv1alpha1.SlapdCluster, readOnly bool) appsv1.StatefulSetSpec {
	d, err := decideDataPlaneImages(sc, r.OperatorImage, r.DefaultImageTag, nil, dataPlaneEpoch)
	if err != nil {
		panic(err)
	}
	return r.buildStatefulSetSpec(sc, readOnly, d.Images)
}
