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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// spec.tuning.writeTimeout becomes olcWriteTimeout, a whole number of seconds
// in which 0 means "never" (ADR-034 amendment 2026-12-06). So the field admits
// whole seconds of 1 or more and nothing else: a fraction has no representation
// on the server, and a 0 would be a second spelling of leaving the field out.
//
// Checked at admission because the value otherwise travels through a ConfigMap
// to an init container and is found wrong at a pod's next start, which may be
// weeks after the apply.
//
// These specs run against the REAL CRD envtest installed, so the valid creates
// also prove the rule installed at all.

var writeTimeoutAdmissionSeq int

func clusterWithTimeoutIn(ctx context.Context, d *time.Duration) *ldapv1alpha1.SlapdCluster {
	writeTimeoutAdmissionSeq++
	ns := fmt.Sprintf("write-timeout-%d", writeTimeoutAdmissionSeq)
	Expect(k8sClient.Create(ctx, &corev1.Namespace{
		Name: ns,
	})).To(Succeed())
	sc := &ldapv1alpha1.SlapdCluster{
		Name: "write-timeout", Namespace: ns,
		Spec: ldapv1alpha1.SlapdClusterSpec{Replicas: 1},
	}
	if d != nil {
		sc.Spec.Tuning.WriteTimeout = &metav1.Duration{Duration: *d}
	}
	return sc
}

var _ = Describe("spec.tuning.writeTimeout is whole seconds, 1s or more (ADR-034)", func() {
	ctx := context.Background()
	dur := func(d time.Duration) *time.Duration { return &d }

	It("admits a cluster that does not set it", func() {
		Expect(k8sClient.Create(ctx, clusterWithTimeoutIn(ctx, nil))).To(Succeed())
	})

	DescribeTable("admits",
		func(d time.Duration) {
			sc := clusterWithTimeoutIn(ctx, dur(d))
			Expect(k8sClient.Create(ctx, sc)).To(Succeed())
			got := &ldapv1alpha1.SlapdCluster{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sc), got)).To(Succeed())
			Expect(got.Spec.Tuning.WriteTimeout).NotTo(BeNil())
			Expect(got.Spec.Tuning.WriteTimeout.Duration).To(Equal(d))
		},
		Entry("the minimum, 1s", time.Second),
		Entry("60s", 60*time.Second),
		// Serialised as 1m30s and 1h0m0s: the rule has to accept what the Go
		// client writes, not only what a person types.
		Entry("90s", 90*time.Second),
		Entry("1h", time.Hour),
	)

	DescribeTable("refuses",
		func(d time.Duration) {
			err := k8sClient.Create(ctx, clusterWithTimeoutIn(ctx, dur(d)))
			Expect(err).To(HaveOccurred(), "writeTimeout %s was admitted", d)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "want a validation error, got: %v", err)
			Expect(err.Error()).To(ContainSubstring("writeTimeout"))
		},
		Entry("0s, which is a second spelling of unset", time.Duration(0)),
		Entry("half a second", 500*time.Millisecond),
		Entry("a fraction above a second", 1500*time.Millisecond),
		Entry("a negative duration", -5*time.Second),
	)
})
