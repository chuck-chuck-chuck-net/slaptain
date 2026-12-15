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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ADR-014 amendment 2026-12-14, decision 2: a single-object backup restores as
// before, and the restore says it was not verified. Whether it was is a
// function of the source key alone: a set either verifies or never gets past
// preflight.
func TestRestoreVerifiedCondition(t *testing.T) {
	cases := []struct {
		key        string
		wantStatus metav1.ConditionStatus
		wantReason string
		wantInMsg  string
	}{
		{"p/c/d/20261215T100000Z/manifest.json", metav1.ConditionTrue, "ManifestVerified", "sha256"},
		{"p/c/d/20261215T100000Z.ldif.gz", metav1.ConditionFalse, "SingleObject", "not verified"},
	}
	for _, tc := range cases {
		c := restoreVerifiedCondition(conditionVerified, tc.key, 3)
		if c.Type != conditionVerified || c.Status != tc.wantStatus || c.Reason != tc.wantReason ||
			!strings.Contains(c.Message, tc.wantInMsg) || c.ObservedGeneration != 3 {
			t.Errorf("restoreVerifiedCondition(%q) = %+v; want %s/%s mentioning %q", tc.key, c, tc.wantStatus, tc.wantReason, tc.wantInMsg)
		}
	}
}
