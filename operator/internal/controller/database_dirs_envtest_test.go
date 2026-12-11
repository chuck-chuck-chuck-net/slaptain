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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The replication mode reaches the init container through the database-dirs
// ConfigMap (ADR-036 amendment of 2026-12-11): applied against a real API
// server, so the key survives server-side apply and follows a mode change.
var _ = Describe("database-dirs ConfigMap carries the replication mode", Ordered, func() {
	const (
		ns      = metav1.NamespaceDefault
		cluster = "dirs-mode"
	)
	ctx := context.Background()
	var r *SlapdClusterReconciler
	var sc *ldapv1alpha1.SlapdCluster

	mode := func() (string, bool) {
		GinkgoHelper()
		err := r.reconcileDatabaseDirsConfigMap(ctx, sc)
		Expect(err).NotTo(HaveOccurred())
		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: databaseDirsConfigMapName(cluster)}, cm)).To(Succeed())
		v, ok := cm.Data[databaseDirsConsumerOnlyKey]
		return v, ok
	}

	BeforeAll(func() {
		sc = &ldapv1alpha1.SlapdCluster{}
		sc.Name, sc.Namespace = cluster, ns
		sc.Spec.Replicas = 2
		sc.Spec.Replication.Enabled = true
		Expect(k8sClient.Create(ctx, sc)).To(Succeed())
		// Admission requires externalPeers for consumer-only; the step reads
		// only the object it is handed, so the mode is set on that.
		sc.Spec.Replication.Mode = "consumer-only"
		r = &SlapdClusterReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
	})
	AfterAll(func() {
		_ = k8sClient.Delete(ctx, &corev1.ConfigMap{Name: databaseDirsConfigMapName(cluster), Namespace: ns})
		_ = k8sClient.Delete(ctx, sc)
	})

	It("says true for a consumer-only cluster", func() {
		v, ok := mode()
		Expect(ok).To(BeTrue())
		Expect(v).To(Equal("true"))
	})

	It("says false once the cluster is promoted to peer mode", func() {
		sc.Spec.Replication.Mode = "peer"
		v, ok := mode()
		Expect(ok).To(BeTrue())
		Expect(v).To(Equal("false"))
	})
})
