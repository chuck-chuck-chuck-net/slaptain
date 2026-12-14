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
	"fmt"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// dataPlaneEpoch is this operator's data-plane epoch (ADR-059). An operator
// upgrade restarts no slapd pod: a cluster with spec.images unset keeps the
// images its StatefulSet runs. A release that needs new slapd/slapd-init images
// or a different pod template RAISES this number, and every defaulted cluster
// whose StatefulSet records a lower one is rolled once to the operator's
// defaults. Raising it is a reviewed change with a docs/UPGRADING.md entry, and
// it is the only way the pod-template goldens (testdata/podtemplate/epoch-N)
// may change.
//
// Epoch 1: ADR-058's enforcement lives in the slapd-init image.
const dataPlaneEpoch = 1

// The two StatefulSet annotations that record a cluster's images (ADR-059).
// Both live on the StatefulSet OBJECT, never its pod template: writing them
// rolls nothing.
const (
	// annotationDataPlaneEpoch is the epoch the StatefulSet's template was
	// written at. Absent counts as 0.
	annotationDataPlaneEpoch = "ldap.chuck-chuck-chuck.net/data-plane-epoch"
	// annotationImagesInput is the spec.images input the images were
	// defaulted from. Written only for a cluster whose images are defaulted;
	// its absence on a defaulted cluster means the images were pinned when
	// last written, so they are not the cluster's defaults.
	annotationImagesInput = "ldap.chuck-chuck-chuck.net/images-input"
)

// dataPlaneImages is the matched slapd / slapd-init pair a cluster runs.
type dataPlaneImages struct {
	Slapd string
	Init  string
}

// imageRecord is what a cluster's read-write StatefulSet records.
type imageRecord struct {
	Images dataPlaneImages
	Epoch  int
	Input  string
}

// imageDecision is the pair to render and the annotations to write with it.
// Input is empty for explicit images, and then not written.
type imageDecision struct {
	Images dataPlaneImages
	Epoch  int
	Input  string
}

// imagesExplicit reports whether the user pinned an image: a tag on slapd or
// slapd-init. Such a cluster resolves exactly as before ADR-059 (decision 4):
// the user's edit rolls, the epoch is not consulted. A repository alone does
// not pin — a mirror registry still takes the operator's default tag, and
// keeps it across operator upgrades like any defaulted cluster.
func imagesExplicit(img ldapv1alpha1.SlapdImages) bool {
	return img.Slapd.Tag != "" || img.Init.Tag != ""
}

// imagesInput is the spec.images input a defaulted pair is resolved from, in
// readable form: the selector normalised (an unset selector and one spelling
// the defaults are the same input) and both repositories as written in spec,
// empty when unset. Recorded on the StatefulSet; a difference is the user's
// edit and resolves fresh.
func imagesInput(img ldapv1alpha1.SlapdImages) string {
	format, flavour := storageFormatCurrent, flavourPure
	if sel := img.Select; sel != nil {
		if sel.StorageFormat != "" {
			format = sel.StorageFormat
		}
		if sel.Flavour != "" {
			flavour = sel.Flavour
		}
	}
	return "select=" + format + "/" + flavour +
		",slapd=" + img.Slapd.Repository + ",init=" + img.Init.Repository
}

// decideDataPlaneImages is ADR-059 decision 1. With spec.images unset, the
// read-write StatefulSet (rec; nil when there is none) is the record:
//
//   - no record, a record without both images, a record whose input differs
//     from the spec's (the user changed the selector or a repository, or
//     removed a pin), or a record below the operator's epoch: resolved fresh —
//     the spec's repositories where set, the operator's otherwise, at the
//     operator's default tag plus the selector's suffix — at the operator's
//     epoch;
//   - otherwise — at the epoch, or above it after an operator rollback — the
//     recorded pair and the recorded epoch, so a rollback rolls nothing and
//     the re-upgrade does not either.
//
// Pinned images (a tag set) resolve from spec alone, as they always have.
func decideDataPlaneImages(sc *ldapv1alpha1.SlapdCluster, operatorImage, defaultTag string,
	rec *imageRecord, operatorEpoch int) (imageDecision, error) {
	suffix, err := imageTagSuffixForSelector(sc.Spec.Images.Select)
	if err != nil {
		return imageDecision{}, err
	}
	fresh := dataPlaneImages{
		Slapd: resolveImageRefSelected(sc.Spec.Images.Slapd,
			defaultDataPlaneRepo(operatorImage, componentSlapd), defaultTag, suffix),
		Init: resolveImageRefSelected(sc.Spec.Images.Init,
			defaultDataPlaneRepo(operatorImage, componentSlapdInit), defaultTag, suffix),
	}
	if imagesExplicit(sc.Spec.Images) {
		return imageDecision{Images: fresh, Epoch: operatorEpoch}, nil
	}
	in := imagesInput(sc.Spec.Images)
	if rec == nil || rec.Images.Slapd == "" || rec.Images.Init == "" ||
		rec.Input != in || rec.Epoch < operatorEpoch {
		return imageDecision{Images: fresh, Epoch: operatorEpoch, Input: in}, nil
	}
	return imageDecision{Images: rec.Images, Epoch: rec.Epoch, Input: in}, nil
}

// imageRecordFrom reads the record off a read-write StatefulSet: the images of
// its init and slapd containers and the two annotations. An unparseable epoch
// counts as 0, which resolves to the operator's defaults.
func imageRecordFrom(sts *appsv1.StatefulSet) *imageRecord {
	rec := &imageRecord{Input: sts.Annotations[annotationImagesInput]}
	if n, err := strconv.Atoi(sts.Annotations[annotationDataPlaneEpoch]); err == nil {
		rec.Epoch = n
	}
	for _, c := range sts.Spec.Template.Spec.InitContainers {
		if c.Name == initContainerName {
			rec.Images.Init = c.Image
		}
	}
	for _, c := range sts.Spec.Template.Spec.Containers {
		if c.Name == slapdContainerName {
			rec.Images.Slapd = c.Image
		}
	}
	return rec
}

// annotations renders the decision as the StatefulSet's object annotations.
func (d imageDecision) annotations() map[string]string {
	out := map[string]string{annotationDataPlaneEpoch: strconv.Itoa(d.Epoch)}
	if d.Input != "" {
		out[annotationImagesInput] = d.Input
	}
	return out
}

// clusterDataPlaneImages decides the cluster's images from its read-write
// StatefulSet <name>. Every StatefulSet and every Job that mounts the
// cluster's volumes resolves through here — both StatefulSets, the mkdir
// Jobs, the backup Job and the restore Job — so the read-only fleet and the
// Jobs run what the read-write fleet runs, and the pair is always resolved
// together (ADR-021's "pin both or neither"; ADR-040's one resolver).
func clusterDataPlaneImages(ctx context.Context, c client.Reader, sc *ldapv1alpha1.SlapdCluster,
	operatorImage, defaultTag string) (imageDecision, error) {
	var rec *imageRecord
	sts := &appsv1.StatefulSet{}
	switch err := c.Get(ctx, client.ObjectKey{Name: sc.Name, Namespace: sc.Namespace}, sts); {
	case err == nil:
		rec = imageRecordFrom(sts)
	case !apierrors.IsNotFound(err):
		return imageDecision{}, fmt.Errorf("read StatefulSet %s for its images: %w", sc.Name, err)
	}
	return decideDataPlaneImages(sc, operatorImage, defaultTag, rec, dataPlaneEpoch)
}
