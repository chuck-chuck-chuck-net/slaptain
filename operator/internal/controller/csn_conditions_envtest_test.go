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
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The CSN-derived conditions against a whole Reconcile pass (#122): a pass
// that reaches observation writes both, so a verdict cannot stand behind a
// gate that stopped the readings. The StatefulSet has no controller here; its
// ready count is written directly.
var _ = Describe("CSN-derived conditions follow their evidence (#122)", Ordered, func() {
	const (
		ns      = metav1.NamespaceDefault
		cluster = "csnconds"
	)
	ctx := context.Background()
	var r *SlapdClusterReconciler
	key := client.ObjectKey{Namespace: ns, Name: cluster}

	read := func() *ldapv1alpha1.SlapdCluster {
		GinkgoHelper()
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(k8sClient.Get(ctx, key, sc)).To(Succeed())
		return sc
	}
	pass := func() {
		GinkgoHelper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeAll(func() {
		sc := &ldapv1alpha1.SlapdCluster{}
		sc.Name, sc.Namespace = cluster, ns
		sc.Spec.Replicas = 3
		sc.Spec.Replication.Enabled = true
		Expect(k8sClient.Create(ctx, sc)).To(Succeed())
		db := &ldapv1alpha1.SlapdDatabase{}
		db.Name, db.Namespace = cluster+"-db", ns
		db.Spec.ClusterRef = cluster
		db.Spec.Suffix = sfxA
		db.Spec.Replication.RIDSegment = ptr.To[int32](1)
		Expect(k8sClient.Create(ctx, db)).To(Succeed())
		r = &SlapdClusterReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient}
	})
	AfterAll(func() {
		_ = k8sClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{Name: cluster + "-db", Namespace: ns})
		_ = k8sClient.Delete(ctx, &appsv1.StatefulSet{Name: cluster, Namespace: ns})
		_ = k8sClient.Delete(ctx, &ldapv1alpha1.SlapdCluster{Name: cluster, Namespace: ns})
	})

	It("does not leave a True verdict standing when the cluster drops to one Ready pod of three", func() {
		pass() // creates the StatefulSet

		sts := &appsv1.StatefulSet{}
		Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
		sts.Status.Replicas, sts.Status.ReadyReplicas = 3, 1
		Expect(k8sClient.Status().Update(ctx, sts)).To(Succeed())

		// The verdicts an earlier, fully Ready pass left behind.
		sc := read()
		for _, t := range []string{podsResponsiveCondition, replicationConvergedCondition} {
			meta.SetStatusCondition(&sc.Status.Conditions, metav1.Condition{
				Type: t, Status: metav1.ConditionTrue, Reason: "FromAnEarlierPass", Message: "stale",
			})
		}
		Expect(k8sClient.Status().Update(ctx, sc)).To(Succeed())

		pass()

		got := read()
		Expect(got.Status.ReadyReplicas).To(Equal(int32(1)), "the pass saw 1 of 3 Ready")
		for _, t := range []string{podsResponsiveCondition, replicationConvergedCondition} {
			c := meta.FindStatusCondition(got.Status.Conditions, t)
			Expect(c).NotTo(BeNil(), t)
			Expect(c.Status).To(Equal(metav1.ConditionUnknown), "%s: %s/%s %q", t, c.Status, c.Reason, c.Message)
			Expect(c.Reason).To(Equal(reasonNoPodsQueried), t)
			Expect(c.Message).To(ContainSubstring("1 of 3"), t)
		}
	})

	It("removes both when replication is turned off", func() {
		sc := read()
		sc.Spec.Replication.Enabled = false
		Expect(k8sClient.Update(ctx, sc)).To(Succeed())

		pass()

		got := read()
		Expect(meta.FindStatusCondition(got.Status.Conditions, podsResponsiveCondition)).To(BeNil())
		Expect(meta.FindStatusCondition(got.Status.Conditions, replicationConvergedCondition)).To(BeNil())
	})
})
