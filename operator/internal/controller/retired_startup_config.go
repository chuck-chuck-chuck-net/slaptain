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

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// retireStartupConfigMap deletes the <cluster>-startup-config ConfigMap an
// operator before ADR-056 published for the init container. Nothing reads it
// any more (ADR-056 decision 6).
//
// Looked up by LIST, which this client serves from the label-filtered cache
// (ADR-044) without a call to the API server, so the steady state, where the
// ConfigMap is long gone, costs nothing. An older operator labelled it for the
// cluster like everything it owns. Only one the SlapdCluster controls is
// deleted; a ConfigMap of that name somebody else made is not the operator's.
func (r *SlapdClusterReconciler) retireStartupConfigMap(ctx context.Context, sc *ldapv1alpha1.SlapdCluster) error {
	var cms corev1.ConfigMapList
	if err := r.List(ctx, &cms, client.InNamespace(sc.Namespace),
		client.MatchingLabels{LabelCluster: clusterLabelValue(sc.Name)}); err != nil {
		return err
	}
	name := sc.Name + "-startup-config"
	for i := range cms.Items {
		cm := &cms.Items[i]
		if cm.Name != name || !metav1.IsControlledBy(cm, sc) {
			continue
		}
		if err := r.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
