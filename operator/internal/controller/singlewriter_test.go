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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-055: the single writer endpoint. The selection rule, the reading of the
// current writer back from the Service, which policy drives <cluster>-write,
// and the condition. All pure.

func TestSingleWriterTarget(t *testing.T) {
	cases := []struct {
		name     string
		current  *int32
		replicas int32
		eligible func(int32) bool
		want     int32
		wantOK   bool
	}{
		{"new endpoint starts on the lowest eligible ordinal", nil, 3, eligibleSet(0, 1, 2), 0, true},
		{"new endpoint skips an ineligible pod-0", nil, 3, eligibleSet(1, 2), 1, true},
		{"an eligible current writer stays", ptr.To[int32](2), 3, eligibleSet(0, 1, 2), 2, true},
		{"an ineligible current writer moves to the lowest eligible", ptr.To[int32](1), 3, eligibleSet(0, 2), 0, true},
		{"the move skips ineligible lower ordinals", ptr.To[int32](0), 3, eligibleSet(2), 2, true},
		{"no return-to-home: pod-0 back, writer stays on 1", ptr.To[int32](1), 3, eligibleSet(0, 1, 2), 1, true},
		{"a writer beyond spec.replicas (scaled down) moves", ptr.To[int32](3), 3, eligibleSet(0, 1, 2, 3), 0, true},
		{"an eligible pod beyond spec.replicas is never chosen", nil, 2, eligibleSet(2, 3), 0, false},
		{"no eligible pod", ptr.To[int32](1), 3, eligibleSet(), 0, false},
		{"no eligible pod and no current", nil, 3, eligibleSet(), 0, false},
		{"zero replicas", nil, 0, eligibleSet(0), 0, false},
		{"a negative current is no current", ptr.To[int32](-1), 2, eligibleSet(1), 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := singleWriterTarget(c.current, c.replicas, c.eligible)
			if ok != c.wantOK || (ok && got != c.want) {
				t.Fatalf("singleWriterTarget = (%d, %v), want (%d, %v)", got, ok, c.want, c.wantOK)
			}
		})
	}
}

func TestCurrentWriterOrdinal(t *testing.T) {
	withPod := func(name string) map[string]string {
		sel := selectorLabels(testClusterName)
		sel[labelStatefulSetPodName] = name
		return sel
	}
	cases := []struct {
		name     string
		selector map[string]string
		want     *int32
	}{
		{"pod-0", withPod(testClusterName + "-0"), ptr.To[int32](0)},
		{"pod-2", withPod(testClusterName + "-2"), ptr.To[int32](2)},
		{"nil selector", nil, nil},
		{"fleet-wide (retired) selector", selectorLabels(testClusterName), nil},
		{"empty pod name", withPod(""), nil},
		{"another cluster's pod", withPod("other-1"), nil},
		{"a read-only replica of this cluster", withPod(testClusterName + "-readonly-0"), nil},
		{"non-canonical ordinal", withPod(testClusterName + "-01"), nil},
		{"no ordinal", withPod(testClusterName), nil},
		{"garbage", withPod(testClusterName + "-x"), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := currentWriterOrdinal(c.selector, testClusterName)
			switch {
			case c.want == nil && got != nil:
				t.Fatalf("currentWriterOrdinal = %d, want no current writer", *got)
			case c.want != nil && got == nil:
				t.Fatalf("currentWriterOrdinal = nil, want %d", *c.want)
			case c.want != nil && *got != *c.want:
				t.Fatalf("currentWriterOrdinal = %d, want %d", *got, *c.want)
			}
		})
	}
}

func TestWriteEndpointDriverFor(t *testing.T) {
	mk := func(single *bool, rotation *bool, mode string) *ldapv1alpha1.SlapdCluster {
		_, sc := writeFixture()
		sc.Spec.SingleWriter.Enabled = single
		sc.Spec.Rotation.Enabled = rotation
		sc.Spec.Rotation.Mode = mode
		return sc
	}
	on, off := new(true), new(false)
	cases := []struct {
		name string
		sc   *ldapv1alpha1.SlapdCluster
		plan rotationPlan
		want writeEndpointDriver
	}{
		{"no policy declared", mk(nil, nil, ""), rotationPlan{}, writeDriverNone},
		{"singleWriter explicitly off", mk(off, nil, ""), rotationPlan{}, writeDriverNone},
		{"rotation moving the writer", mk(nil, on, ""), rotationPlan{WriterActive: true}, writeDriverRotation},
		{"rotation declared but faulty", mk(nil, on, ""), rotationPlan{}, writeDriverNone},
		{"singleWriter alone", mk(on, nil, ""), rotationPlan{}, writeDriverSingleWriter},
		{"singleWriter with rotation off", mk(on, off, ""), rotationPlan{}, writeDriverSingleWriter},
		{"singleWriter with PurgeOnly", mk(on, on, ldapv1alpha1.RotationModePurgeOnly),
			rotationPlan{PhasesActive: true}, writeDriverSingleWriter},
		{"singleWriter with WriteOnly", mk(on, on, ldapv1alpha1.RotationModeWriteOnly),
			rotationPlan{WriterActive: true}, writeDriverDeclaredTwice},
		{"singleWriter with PurgeAndWrite", mk(on, on, ldapv1alpha1.RotationModePurgeAndWrite),
			rotationPlan{WriterActive: true, PhasesActive: true}, writeDriverDeclaredTwice},
		{"singleWriter with the default mode", mk(on, on, ""),
			rotationPlan{WriterActive: true, PhasesActive: true}, writeDriverDeclaredTwice},
		// Judged on the declaration, like ScheduleDeclaredTwice: a rotation
		// that is faulty today does not hand the endpoint to the single writer
		// only to take it back once the fault is fixed.
		{"singleWriter with a faulty WriteOnly rotation", mk(on, on, ldapv1alpha1.RotationModeWriteOnly),
			rotationPlan{}, writeDriverDeclaredTwice},
		{"nil cluster", nil, rotationPlan{}, writeDriverNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := writeEndpointDriverFor(c.sc, c.plan); got != c.want {
				t.Fatalf("writeEndpointDriverFor = %d, want %d", got, c.want)
			}
		})
	}
}

func TestWriterPassedOver(t *testing.T) {
	terminating := pod(1, true)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	pods := []corev1.Pod{pod(0, false), terminating, pod(2, true)}
	got := writerPassedOver(pods, testClusterName, 4, map[int32]bool{2: true})
	want := []string{
		testClusterName + "-0: not Ready",
		testClusterName + "-1: terminating",
		testClusterName + "-2: holds a database read-only under the authorship gate (ADR-036)",
		testClusterName + "-3: no pod",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("writerPassedOver =\n  %q\nwant\n  %q", got, want)
	}
	// An eligible pod is not passed over and is not named.
	if got := writerPassedOver([]corev1.Pod{pod(0, true)}, testClusterName, 1, nil); len(got) != 0 {
		t.Fatalf("an eligible pod was reported as passed over: %q", got)
	}
}

func TestSingleWriterCondition(t *testing.T) {
	_, sc := writeFixture()
	sc.Generation = 7

	c := singleWriterConditionFor(sc, 2, true, nil)
	if c.Type != "SingleWriterSelected" || c.Status != metav1.ConditionTrue || c.Reason != "Selected" {
		t.Fatalf("selected: got %s=%s/%s", c.Type, c.Status, c.Reason)
	}
	if !strings.Contains(c.Message, testClusterName+"-2") {
		t.Fatalf("selected: message does not name the writer: %q", c.Message)
	}
	if c.ObservedGeneration != 7 {
		t.Fatalf("observedGeneration = %d, want 7", c.ObservedGeneration)
	}

	why := []string{testClusterName + "-0: not Ready", testClusterName + "-1: no pod"}
	c = singleWriterConditionFor(sc, 0, false, why)
	if c.Status != metav1.ConditionFalse || c.Reason != "NoEligibleWriter" {
		t.Fatalf("no writer: got %s/%s", c.Status, c.Reason)
	}
	for _, w := range why {
		if !strings.Contains(c.Message, w) {
			t.Fatalf("no writer: message does not say %q: %q", w, c.Message)
		}
	}
	// Must not read as "pod-0 selected".
	if strings.Contains(c.Message, "selects "+testClusterName+"-0") {
		t.Fatalf("no writer: message names a writer: %q", c.Message)
	}
}

func TestWriteEndpointDeclaredTwiceCondition(t *testing.T) {
	_, sc := writeFixture()
	for _, typ := range []string{"SingleWriterSelected", writeEndpointCondition} {
		c := writeEndpointDeclaredTwiceCondition(sc, typ)
		if c.Type != typ || c.Status != metav1.ConditionFalse || c.Reason != "WriteEndpointDeclaredTwice" {
			t.Fatalf("got %s=%s/%s, want %s=False/WriteEndpointDeclaredTwice", c.Type, c.Status, c.Reason, typ)
		}
		for _, field := range []string{"spec.singleWriter", "spec.rotation"} {
			if !strings.Contains(c.Message, field) {
				t.Fatalf("message does not name %s: %q", field, c.Message)
			}
		}
	}
}
