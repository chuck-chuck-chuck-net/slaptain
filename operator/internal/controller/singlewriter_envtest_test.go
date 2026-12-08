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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-055 wiring against a real API server: reconcileWriteService reads pods,
// authorship holds and the Service's own selector, and applies the result.
// Pods here have no kubelet; their Ready condition is written directly.
var _ = Describe("Single writer endpoint (ADR-055)", Ordered, func() {
	const (
		ns      = metav1.NamespaceDefault
		cluster = "sw"
		// noService is what pass reports when <cluster>-write does not exist.
		noService = "<no service>"
	)
	ctx := context.Background()
	var r *SlapdClusterReconciler
	var sc *ldapv1alpha1.SlapdCluster

	setReady := func(ordinal int32, ready bool) {
		p := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: fmt.Sprintf("%s-%d", cluster, ordinal)}, p)).To(Succeed())
		status := corev1.ConditionFalse
		if ready {
			status = corev1.ConditionTrue
		}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
		Expect(k8sClient.Status().Update(ctx, p)).To(Succeed())
	}
	// pass runs the write-endpoint step of one reconcile pass and returns the
	// pod the Service selects ("" for none or fleet-wide; noService when the
	// Service does not exist).
	pass := func() string {
		GinkgoHelper()
		_, err := r.reconcileWriteService(ctx, sc, evaluateRotation(sc), time.Now())
		Expect(err).NotTo(HaveOccurred())
		svc := &corev1.Service{}
		err = k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster + "-write"}, svc)
		if errors.IsNotFound(err) {
			return noService
		}
		Expect(err).NotTo(HaveOccurred())
		return svc.Spec.Selector[labelStatefulSetPodName]
	}
	cond := func(t string) *metav1.Condition {
		return meta.FindStatusCondition(sc.Status.Conditions, t)
	}

	BeforeAll(func() {
		sc = &ldapv1alpha1.SlapdCluster{}
		sc.Name, sc.Namespace = cluster, ns
		sc.Spec.Replicas = 3
		Expect(k8sClient.Create(ctx, sc)).To(Succeed())
		r = &SlapdClusterReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
		for o := range int32(3) {
			p := &corev1.Pod{}
			p.Name, p.Namespace = fmt.Sprintf("%s-%d", cluster, o), ns
			p.Labels = selectorLabels(cluster)
			p.Spec.Containers = []corev1.Container{{Name: componentSlapd, Image: componentSlapd}}
			Expect(k8sClient.Create(ctx, p)).To(Succeed())
			setReady(o, true)
		}
	})
	AfterAll(func() {
		for o := range int32(3) {
			p := &corev1.Pod{}
			p.Name, p.Namespace = fmt.Sprintf("%s-%d", cluster, o), ns
			_ = k8sClient.Delete(ctx, p, client.GracePeriodSeconds(0))
		}
		_ = k8sClient.Delete(ctx, &corev1.Service{Name: cluster + "-write", Namespace: ns})
		_ = k8sClient.Delete(ctx, &ldapv1alpha1.SlapdDatabase{Name: cluster + "-db", Namespace: ns})
		_ = k8sClient.Delete(ctx, sc)
	})

	It("creates no endpoint for a cluster that did not ask", func() {
		Expect(pass()).To(Equal(noService))
		Expect(cond(singleWriterCondition)).To(BeNil())
	})

	It("starts on the lowest eligible ordinal", func() {
		sc.Spec.SingleWriter.Enabled = new(true)
		Expect(pass()).To(Equal(cluster + "-0"))
		c := cond(singleWriterCondition)
		Expect(c).NotTo(BeNil())
		Expect(c.Status).To(Equal(metav1.ConditionTrue))
		Expect(c.Reason).To(Equal("Selected"))
		Expect(c.Message).To(ContainSubstring(cluster + "-0"))
	})

	It("moves to the lowest eligible ordinal when the writer is not Ready", func() {
		setReady(0, false)
		Expect(pass()).To(Equal(cluster + "-1"))
	})

	It("does not move back when the old writer returns", func() {
		setReady(0, true)
		Expect(pass()).To(Equal(cluster + "-1"))
	})

	It("skips a pod held by the authorship gate", func() {
		db := &ldapv1alpha1.SlapdDatabase{}
		db.Name, db.Namespace = cluster+"-db", ns
		db.Spec.ClusterRef = cluster
		db.Spec.Suffix = sfxA
		db.Spec.Replication.RIDSegment = ptr.To[int32](1)
		Expect(k8sClient.Create(ctx, db)).To(Succeed())
		db.Status.AuthorshipHolds = []ldapv1alpha1.AuthorshipHold{
			{Pod: cluster + "-0", Ordinal: 0, ServerID: 1, Reason: "Behind"},
		}
		Expect(k8sClient.Status().Update(ctx, db)).To(Succeed())
		// The writer (1) goes away; 0 is Ready but held, so 2 is chosen.
		setReady(1, false)
		Expect(pass()).To(Equal(cluster + "-2"))
		db.Status.AuthorshipHolds = nil
		Expect(k8sClient.Status().Update(ctx, db)).To(Succeed())
		setReady(1, true)
	})

	It("keeps the selector when no pod is eligible, and says why", func() {
		for o := range int32(3) {
			setReady(o, false)
		}
		Expect(pass()).To(Equal(cluster + "-2"))
		c := cond(singleWriterCondition)
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal("NoEligibleWriter"))
		Expect(c.Message).To(ContainSubstring(cluster + "-0: not Ready"))
		Expect(c.Message).To(ContainSubstring(cluster + "-2: not Ready"))
		for o := range int32(3) {
			setReady(o, true)
		}
		Expect(pass()).To(Equal(cluster + "-2"))
	})

	It("refuses a rotation that moves the endpoint, and does not move it", func() {
		sc.Spec.Rotation.Enabled = new(true)
		sc.Spec.Rotation.Mode = ldapv1alpha1.RotationModeWriteOnly
		sc.Spec.Rotation.SlotLength = &metav1.Duration{Duration: 10 * time.Second}
		setReady(2, false)
		Expect(pass()).To(Equal(cluster + "-2"))
		for _, t := range []string{singleWriterCondition, writeEndpointCondition} {
			c := cond(t)
			Expect(c).NotTo(BeNil(), t)
			Expect(c.Status).To(Equal(metav1.ConditionFalse), t)
			Expect(c.Reason).To(Equal("WriteEndpointDeclaredTwice"), t)
		}
		setReady(2, true)
	})

	It("composes with PurgeOnly: the writer stays put", func() {
		sc.Spec.Rotation.Mode = ldapv1alpha1.RotationModePurgeOnly
		Expect(pass()).To(Equal(cluster + "-2"))
		Expect(cond(singleWriterCondition).Reason).To(Equal("Selected"))
		Expect(cond(writeEndpointCondition)).To(BeNil())
		sc.Spec.Rotation = ldapv1alpha1.SlapdRotationConfig{}
	})

	It("widens the endpoint to the fleet when turned off, and keeps it", func() {
		sc.Spec.SingleWriter.Enabled = nil
		Expect(pass()).To(Equal(""))
		Expect(cond(singleWriterCondition)).To(BeNil())
		svc := &corev1.Service{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: cluster + "-write"}, svc)).To(Succeed())
		Expect(svc.Spec.Selector).To(Equal(selectorLabels(cluster)))
	})

	It("starts from the lowest eligible ordinal when turned back on over a fleet-wide Service", func() {
		sc.Spec.SingleWriter.Enabled = new(true)
		Expect(pass()).To(Equal(cluster + "-0"))
	})
})
