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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// olcWriteTimeout is converged live on every pod, read-write and read-only
// (ADR-056 decision 5, ADR-024 R1). Unset is slapd's default 0, and slaptest
// writes that 0 into every configuration it bootstraps, so absent and "0" are
// one state: neither is rewritten when the field is unset.

func TestDesiredWriteTimeout(t *testing.T) {
	cases := []struct {
		name        string
		d           *time.Duration
		want        string
		wantProblem bool
	}{
		{"not set", nil, "", false},
		{"60s", new(60 * time.Second), "60", false},
		{"1m30s", new(90 * time.Second), "90", false},
		{"the minimum", new(time.Second), "1", false},
		{"a fraction", new(1500 * time.Millisecond), "", true},
		{"below a second", new(500 * time.Millisecond), "", true},
		{"zero", new(time.Duration(0)), "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := &ldapv1alpha1.SlapdCluster{}
			if tc.d != nil {
				sc.Spec.Tuning.WriteTimeout = &metav1.Duration{Duration: *tc.d}
			}
			got, problem := desiredWriteTimeout(sc)
			if got != tc.want || (problem != "") != tc.wantProblem {
				t.Fatalf("desiredWriteTimeout = %q, %q; want %q, problem=%v",
					got, problem, tc.want, tc.wantProblem)
			}
			if tc.wantProblem && !strings.Contains(problem, "writeTimeout") {
				t.Errorf("the problem must name the field: %q", problem)
			}
		})
	}
}

func TestPlanWriteTimeout(t *testing.T) {
	cases := []struct {
		name    string
		want    string
		current []string
		op      configWriteOp
		value   string
	}{
		{"unset, absent", "", nil, configNoop, ""},
		{"unset, the bootstrap 0", "", []string{"0"}, configNoop, ""},
		{"unset, a value left by an earlier setting", "", []string{"60"}, configDelete, ""},
		{"unset, two values", "", []string{"0", "60"}, configDelete, ""},
		{"set, absent", "60", nil, configReplace, "60"},
		{"set, over the bootstrap 0", "60", []string{"0"}, configReplace, "60"},
		{"set, already there", "60", []string{"60"}, configNoop, ""},
		{"set, already there with spaces", "60", []string{" 60 "}, configNoop, ""},
		{"set, another value", "60", []string{"30"}, configReplace, "60"},
		{"set, two values", "60", []string{"60", "30"}, configReplace, "60"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op, value := planWriteTimeout(tc.want, tc.current)
			if op != tc.op || value != tc.value {
				t.Fatalf("planWriteTimeout(%q, %q) = %v, %q; want %v, %q",
					tc.want, tc.current, op, value, tc.op, tc.value)
			}
		})
	}
}
