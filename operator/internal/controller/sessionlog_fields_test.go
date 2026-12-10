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

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// A SlapdDatabase stored before ADR-056 may still carry a value admission now
// refuses. It is reported on TunablesConverged, naming the field and the value;
// the database gets its journal regardless (ADR-056 decision 4).
func TestSessionlogFieldsUnavailable(t *testing.T) {
	i := func(v int32) *int32 { return &v }
	cases := []struct {
		name     string
		source   string
		size     *int32
		mentions []string
	}{
		{name: "neither field"},
		{name: "Accesslog", source: ldapv1alpha1.SyncprovSessionlogSourceAccesslog},
		{name: "the in-memory source", source: ldapv1alpha1.SyncprovSessionlogSourceInMemory,
			mentions: []string{"spec.replication.syncprovSessionlogSource", "InMemory"}},
		{name: "a size", size: i(5000),
			mentions: []string{"spec.replication.syncprovSessionlog", "5000"}},
		{name: "a size of 0", size: i(0),
			mentions: []string{"spec.replication.syncprovSessionlog", "0"}},
		{name: "both", source: ldapv1alpha1.SyncprovSessionlogSourceInMemory, size: i(100),
			mentions: []string{"InMemory", "100"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sd := &ldapv1alpha1.SlapdDatabase{}
			sd.Spec.Replication.SyncprovSessionlogSource = tc.source
			sd.Spec.Replication.SyncprovSessionlog = tc.size
			msg := sessionlogFieldsUnavailable(sd)
			if len(tc.mentions) == 0 {
				if msg != "" {
					t.Fatalf("nothing to report, got %q", msg)
				}
				return
			}
			if msg == "" {
				t.Fatal("a refused value must be reported")
			}
			for _, m := range tc.mentions {
				if !strings.Contains(msg, m) {
					t.Errorf("message %q does not mention %q", msg, m)
				}
			}
		})
	}
}
