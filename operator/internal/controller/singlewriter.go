/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The single writer endpoint (ADR-055): spec.singleWriter publishes
// <cluster>-write on exactly one read-write pod, and keeps it there until that
// pod cannot take writes.
//
// It reuses the rotating endpoint's parts (writeservice.go, writerotation.go):
// the Service shape, per-pod readiness, the authorship-hold reading,
// eligibleForWrites and the retirement to a fleet-wide selector. What is new is
// the selection rule and the condition, both here and both pure.
//
// The Service's selector is the only record of who the writer is. There is no
// status field: each pass reads the selector back and decides from it.

// singleWriterCondition is the condition type ADR-055 decision 5 publishes.
const singleWriterCondition = "SingleWriterSelected"

const (
	reasonSingleWriterSelected = "Selected"
	// reasonWriteEndpointDeclaredTwice: spec.singleWriter and a rotation mode
	// that moves the endpoint both declare who <cluster>-write selects.
	// Refused rather than resolved by precedence, the shape of
	// ScheduleDeclaredTwice (ADR-055 decision 6).
	reasonWriteEndpointDeclaredTwice = "WriteEndpointDeclaredTwice"
)

// singleWriterTarget is ADR-055 decision 2: the writer is sticky.
//
// The current writer stays while it is eligible and inside spec.replicas.
// Otherwise the writer is the lowest-ordinal eligible pod. A new endpoint
// (current nil) starts there too. There is no return-to-home: a pod that comes
// back does not take the writer back from an eligible one.
//
// false means no pod is eligible. The caller leaves the selector where it is
// (decision 4): a Service selecting nothing is a total write outage.
func singleWriterTarget(current *int32, replicas int32, eligible func(int32) bool) (int32, bool) {
	if current != nil && *current >= 0 && *current < replicas && eligible(*current) {
		return *current, true
	}
	for o := range replicas {
		if eligible(o) {
			return o, true
		}
	}
	return -1, false
}

// currentWriterOrdinal reads the writer back from the Service's own selector.
// nil means there is no current writer: no pod-name entry (a retired,
// fleet-wide Service), or one that does not name a read-write pod of this
// cluster. A read-only replica's name parses to an ordinal from the right, so
// the parsed ordinal is spelled back and compared, as readyOrdinals does.
func currentWriterOrdinal(selector map[string]string, cluster string) *int32 {
	name := selector[labelStatefulSetPodName]
	if name == "" {
		return nil
	}
	ord, err := podOrdinal(name)
	if err != nil || statefulSetPodName(cluster, ord) != name {
		return nil
	}
	return &ord
}

// writeEndpointDriver names which policy, if any, drives <cluster>-write.
type writeEndpointDriver int

const (
	// writeDriverNone: nobody selects a pod; an existing Service is widened to
	// the fleet, and none is created.
	writeDriverNone writeEndpointDriver = iota
	// writeDriverRotation: ADR-037's rotating endpoint.
	writeDriverRotation
	// writeDriverSingleWriter: ADR-055's sticky single writer.
	writeDriverSingleWriter
	// writeDriverDeclaredTwice: both declared; nobody moves the endpoint.
	writeDriverDeclaredTwice
)

// writeEndpointDriverFor decides which policy drives <cluster>-write this pass.
//
// The conflict is judged on the DECLARATION — spec.rotation.enabled with a mode
// that moves the endpoint — not on whether the rotation is usable this pass.
// That is how ScheduleDeclaredTwice is judged too, and it keeps the endpoint
// from changing hands when a faulty rotation block is fixed.
func writeEndpointDriverFor(sc *ldapv1alpha1.SlapdCluster, plan rotationPlan) writeEndpointDriver {
	if sc == nil {
		return writeDriverNone
	}
	single := sc.Spec.SingleWriter.Enabled != nil && *sc.Spec.SingleWriter.Enabled
	r := sc.Spec.Rotation
	rotationMovesEndpoint := r.Enabled != nil && *r.Enabled &&
		r.Mode != ldapv1alpha1.RotationModePurgeOnly
	switch {
	case single && rotationMovesEndpoint:
		return writeDriverDeclaredTwice
	case single:
		return writeDriverSingleWriter
	case plan.WriterActive:
		return writeDriverRotation
	default:
		return writeDriverNone
	}
}

// writerPassedOver says, per read-write ordinal below replicas, why that pod is
// not eligible to take writes. An eligible pod is not listed. The reasons use
// the same readings as eligibleForWrites, spelled out for the condition.
func writerPassedOver(pods []corev1.Pod, cluster string, replicas int32, held map[int32]bool) []string {
	byOrdinal := map[int32]*corev1.Pod{}
	for i := range pods {
		ord, err := podOrdinal(pods[i].Name)
		if err != nil || statefulSetPodName(cluster, ord) != pods[i].Name {
			continue
		}
		byOrdinal[ord] = &pods[i]
	}
	out := make([]string, 0, replicas)
	for o := range replicas {
		p := byOrdinal[o]
		why := ""
		switch {
		case p == nil:
			why = "no pod"
		case p.DeletionTimestamp != nil:
			why = "terminating"
		case !podReportsReady(p):
			why = "not Ready"
		case held[o]:
			why = "holds a database read-only under the authorship gate (ADR-036)"
		default:
			continue
		}
		out = append(out, statefulSetPodName(cluster, o)+": "+why)
	}
	return out
}

// singleWriterConditionFor renders SingleWriterSelected (ADR-055 decision 5).
func singleWriterConditionFor(
	sc *ldapv1alpha1.SlapdCluster, writer int32, ok bool, passedOver []string,
) metav1.Condition {
	cond := metav1.Condition{
		Type:               singleWriterCondition,
		LastTransitionTime: metav1.Now(),
	}
	cluster := ""
	if sc != nil {
		cond.ObservedGeneration = sc.Generation
		cluster = sc.Name
	}
	if !ok {
		cond.Status = metav1.ConditionFalse
		cond.Reason = reasonNoEligibleWriter
		cond.Message = "no read-write pod is eligible to take writes, so the write endpoint " +
			"keeps the selector it has and starts working when that pod is Ready again. " +
			"Passed over: " + strings.Join(passedOver, "; ")
		return cond
	}
	cond.Status = metav1.ConditionTrue
	cond.Reason = reasonSingleWriterSelected
	cond.Message = fmt.Sprintf("the write endpoint selects %s", statefulSetPodName(cluster, writer))
	return cond
}

// writeEndpointDeclaredTwiceCondition renders the refusal of ADR-055 decision
// 6. It is published as SingleWriterSelected and as WriteEndpointRotating, so
// a reader of either feature's condition sees why the endpoint does not move.
func writeEndpointDeclaredTwiceCondition(sc *ldapv1alpha1.SlapdCluster, condType string) metav1.Condition {
	svc := "<cluster>-write"
	cond := metav1.Condition{
		Type:               condType,
		Status:             metav1.ConditionFalse,
		Reason:             reasonWriteEndpointDeclaredTwice,
		LastTransitionTime: metav1.Now(),
	}
	if sc != nil {
		cond.ObservedGeneration = sc.Generation
		svc = writeServiceName(sc.Name)
	}
	cond.Message = "spec.singleWriter.enabled is true AND spec.rotation is enabled with a mode " +
		"that moves the write endpoint (PurgeAndWrite or WriteOnly). Both declare which pod " +
		svc + " selects, so neither is taken: the endpoint keeps the selector it has. Turn " +
		"one of them off, or set spec.rotation.mode to PurgeOnly, which staggers the purges " +
		"and leaves the writer to spec.singleWriter"
	return cond
}
