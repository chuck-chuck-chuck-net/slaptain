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
)

// TestCSNReadingsGate: readings are taken once enough pods are Ready to judge,
// min(2, desired) — which admits a one-pod cluster and no multi-pod case that
// was not admitted before (#122, ADR-030 amendment 2026-12-17).
func TestCSNReadingsGate(t *testing.T) {
	cases := []struct {
		name           string
		enabled        bool
		ready, desired int32
		databases      int
		want           bool
		whyHas         string
	}{
		{"one desired, one Ready", true, 1, 1, 1, true, ""},
		{"one desired, none Ready", true, 0, 1, 1, false, "0 of 1"},
		{"three desired, two Ready", true, 2, 3, 1, true, ""},
		{"three desired, one Ready", true, 1, 3, 1, false, "1 of 3"},
		{"three desired, none Ready", true, 0, 3, 2, false, "0 of 3"},
		{"no database", true, 3, 3, 0, false, "no database"},
		{"replication off", false, 3, 3, 1, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := csnReadingsGate(c.enabled, c.ready, c.desired, c.databases)
			if got != c.want {
				t.Errorf("csnReadingsGate(enabled=%v, ready=%d, desired=%d, dbs=%d) = %v, want %v",
					c.enabled, c.ready, c.desired, c.databases, got, c.want)
			}
			if !strings.Contains(why, c.whyHas) {
				t.Errorf("why = %q, want it to contain %q", why, c.whyHas)
			}
		})
	}
}
