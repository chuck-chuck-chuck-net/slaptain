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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-061 against a real API server: status.formedAt is applied under its own
// field manager, and the main status apply — built from whatever the pass
// read, possibly before the formation write — never removes it.
var _ = Describe("Formation record (ADR-061)", Ordered, func() {
	const (
		ns      = metav1.NamespaceDefault
		cluster = "formation"
	)
	ctx := context.Background()
	var r *SlapdClusterReconciler

	read := func() *ldapv1alpha1.SlapdCluster {
		GinkgoHelper()
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster}, sc)).To(Succeed())
		return sc
	}
	// managerOwnsFormedAt reports whether the named field manager owns
	// status.formedAt on the stored object.
	managerOwnsFormedAt := func(sc *ldapv1alpha1.SlapdCluster, manager string) bool {
		for _, mf := range sc.ManagedFields {
			if mf.Manager == manager && mf.FieldsV1 != nil &&
				strings.Contains(mf.FieldsV1.GetRawString(), `"f:formedAt"`) {
				return true
			}
		}
		return false
	}

	BeforeAll(func() {
		sc := &ldapv1alpha1.SlapdCluster{}
		sc.Name, sc.Namespace = cluster, ns
		sc.Spec.Replicas = 1
		Expect(k8sClient.Create(ctx, sc)).To(Succeed())
		r = &SlapdClusterReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient}
	})
	AfterAll(func() {
		_ = k8sClient.Delete(ctx, &ldapv1alpha1.SlapdCluster{Name: cluster, Namespace: ns})
	})

	It("survives a main status apply built from a read that predates it", func() {
		stale := read()
		Expect(stale.Status.FormedAt).To(BeNil())

		sc := stale.DeepCopy()
		Expect(r.markFormed(ctx, sc, 1, 1)).To(Succeed())
		Expect(sc.Status.FormedAt).NotTo(BeNil(), "the pass that writes it sets it in memory")
		formed := read().Status.FormedAt
		Expect(formed).NotTo(BeNil())

		// A later pass whose read predates the formation write.
		stale.Status.Phase = ldapv1alpha1.PhaseDegraded
		Expect(r.applyStatus(ctx, stale)).To(Succeed())

		got := read()
		Expect(got.Status.Phase).To(Equal(ldapv1alpha1.PhaseDegraded), "the main apply landed")
		Expect(got.Status.FormedAt).NotTo(BeNil(), "the main apply removed formedAt")
		Expect(got.Status.FormedAt.Equal(formed)).To(BeTrue())
		Expect(managerOwnsFormedAt(got, fieldManager)).To(BeFalse())
	})

	It("is written once: a later full pass adopts the stored value", func() {
		formed := read().Status.FormedAt
		Expect(formed).NotTo(BeNil())

		stale := read()
		stale.Status.FormedAt = nil // as a cache read older than the write
		Expect(r.markFormed(ctx, stale, 1, 1)).To(Succeed())
		Expect(stale.Status.FormedAt.Equal(formed)).To(BeTrue())
		Expect(read().Status.FormedAt.Equal(formed)).To(BeTrue())
	})

	It("carries the main status even when the pass holds formedAt in memory", func() {
		sc := read()
		Expect(sc.Status.FormedAt).NotTo(BeNil())
		sc.Status.Phase = ldapv1alpha1.PhaseRunning
		Expect(r.applyStatus(ctx, sc)).To(Succeed())
		got := read()
		Expect(got.Status.Phase).To(Equal(ldapv1alpha1.PhaseRunning))
		Expect(managerOwnsFormedAt(got, fieldManager)).To(BeFalse(), "the main manager took formedAt")
		Expect(managerOwnsFormedAt(got, formationFieldManager)).To(BeTrue())
	})
})
