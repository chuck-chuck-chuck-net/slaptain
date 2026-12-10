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
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// An operator before ADR-056 left <cluster>-startup-config behind, owned by the
// SlapdCluster and labelled for it. The new operator removes it, once, and a
// ConfigMap of that name the cluster does not control stays.
func TestRetireStartupConfigMap(t *testing.T) {
	ctx := context.Background()
	s := ridScheme(t)
	sc := labelsTestCluster()
	name := sc.Name + "-startup-config"
	key := client.ObjectKey{Namespace: sc.Namespace, Name: name}

	owned := &corev1.ConfigMap{Name: name, Namespace: sc.Namespace,
		Labels: withOperatorLabels(sc.Name, nil),
		Data:   map[string]string{"startup-config": ""}}
	if err := controllerutil.SetControllerReference(sc, owned, s); err != nil {
		t.Fatal(err)
	}
	other := &corev1.ConfigMap{Name: sc.Name + "-database-dirs", Namespace: sc.Namespace,
		Labels: withOperatorLabels(sc.Name, nil)}
	if err := controllerutil.SetControllerReference(sc, other, s); err != nil {
		t.Fatal(err)
	}

	t.Run("the cluster's own is removed, and a second pass is a no-op", func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(s).WithObjects(owned.DeepCopy(), other.DeepCopy()).Build()
		r := goldenReconciler()
		r.Client, r.Scheme = c, s
		for pass := range 2 {
			if err := r.retireStartupConfigMap(ctx, sc); err != nil {
				t.Fatalf("pass %d: %v", pass, err)
			}
			if err := c.Get(ctx, key, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
				t.Fatalf("pass %d: %s still there (err %v)", pass, name, err)
			}
		}
		if err := c.Get(ctx, client.ObjectKeyFromObject(other), &corev1.ConfigMap{}); err != nil {
			t.Fatalf("another ConfigMap of the cluster was touched: %v", err)
		}
	})

	t.Run("one the cluster does not control stays", func(t *testing.T) {
		users := &corev1.ConfigMap{Name: name, Namespace: sc.Namespace,
			Labels: withOperatorLabels(sc.Name, nil)}
		c := fake.NewClientBuilder().WithScheme(s).WithObjects(users).Build()
		r := goldenReconciler()
		r.Client, r.Scheme = c, s
		if err := r.retireStartupConfigMap(ctx, sc); err != nil {
			t.Fatal(err)
		}
		if err := c.Get(ctx, key, &corev1.ConfigMap{}); err != nil {
			t.Fatalf("a ConfigMap the cluster does not control was deleted: %v", err)
		}
	})
}
