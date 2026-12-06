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

	ldap "github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// olcWriteTimeout, the second member of the startup-only table and the first
// that is not per database (ADR-034 amendment 2026-12-06).
//
// The record is pinned in literal bytes for the reason startup_config_test.go
// gives: it is a contract with a program in another image. It keeps the three
// fields, with `cn=config` where a per-database record names a suffix, so a
// converger that predates the attribute refuses the line by its name and
// converges the rest.

func clusterWithWriteTimeout(d time.Duration) *ldapv1alpha1.SlapdCluster {
	sc := clusterNamed("slapd")
	sc.Spec.Tuning.WriteTimeout = &metav1.Duration{Duration: d}
	return sc
}

func TestStartupConfigCarriesTheWriteTimeout(t *testing.T) {
	const acc = ldapv1alpha1.SyncprovSessionlogSourceAccesslog
	oneDB := dbList(sdStartup("db1", "slapd", "dc=example,dc=org", acc))
	const dbLine = "olcSpSessionlogSource\tdc=example,dc=org\tcn=accesslog-db1\n"

	cases := []struct {
		name string
		sc   *ldapv1alpha1.SlapdCluster
		dbs  []ldapv1alpha1.SlapdDatabase
		want string
	}{
		{
			// Unset is slapd's default. No line: the converger removes a value
			// an earlier setting left, which is how clearing the field returns
			// a pod to 0.
			name: "unset: no record",
			sc:   clusterNamed("slapd"),
			want: "",
		},
		{
			name: "unset beside a database: the table is what it always was",
			sc:   clusterNamed("slapd"),
			dbs:  oneDB,
			want: dbLine,
		},
		{
			name: "60s, in seconds",
			sc:   clusterWithWriteTimeout(60 * time.Second),
			want: "olcWriteTimeout\tcn=config\t60\n",
		},
		{
			name: "5m is 300",
			sc:   clusterWithWriteTimeout(5 * time.Minute),
			want: "olcWriteTimeout\tcn=config\t300\n",
		},
		{
			name: "1m30s is 90",
			sc:   clusterWithWriteTimeout(90 * time.Second),
			want: "olcWriteTimeout\tcn=config\t90\n",
		},
		{
			name: "beside a database, in a stable order",
			sc:   clusterWithWriteTimeout(60 * time.Second),
			dbs:  oneDB,
			want: dbLine + "olcWriteTimeout\tcn=config\t60\n",
		},
		{
			// Past admission only (an object stored before the rule, or
			// validation off). Never rounded into a value nobody asked for.
			name: "a fraction of a second is not written",
			sc:   clusterWithWriteTimeout(1500 * time.Millisecond),
			want: "",
		},
		{
			name: "zero is not written",
			sc:   clusterWithWriteTimeout(0),
			want: "",
		},
		{
			name: "a negative duration is not written",
			sc:   clusterWithWriteTimeout(-5 * time.Second),
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := startupConfigFor(tc.sc, tc.dbs).render(); got != tc.want {
				t.Fatalf("render() =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// A value the operator cannot write is said, never dropped in silence
// (ADR-024 R4).
func TestDesiredWriteTimeoutNamesAnUnusableValue(t *testing.T) {
	for _, d := range []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond, -time.Second} {
		value, problem := desiredWriteTimeout(clusterWithWriteTimeout(d))
		if value != "" {
			t.Errorf("%v: value = %q, want none", d, value)
		}
		if !strings.Contains(problem, d.String()) {
			t.Errorf("%v: problem %q does not name the value", d, problem)
		}
	}
	if value, problem := desiredWriteTimeout(clusterNamed("slapd")); value != "" || problem != "" {
		t.Errorf("unset: got (%q, %q), want nothing and no problem", value, problem)
	}
	if value, problem := desiredWriteTimeout(clusterWithWriteTimeout(time.Minute)); value != "60" || problem != "" {
		t.Errorf("1m: got (%q, %q), want (\"60\", \"\")", value, problem)
	}
}

// Unset is slapd's default 0, which every bootstrapped configuration carries
// as a literal `olcWriteTimeout: 0`. That and absence are one state.
func TestCompareWriteTimeout(t *testing.T) {
	tests := []struct {
		name     string
		want     string
		live     []string
		diverged bool
		got      string
	}{
		{"unset, absent", "", nil, false, ""},
		{"unset, the bootstrap zero", "", []string{"0"}, false, ""},
		{"unset, a leftover value", "", []string{"60"}, true, "60"},
		{"set and in force", "60", []string{"60"}, false, ""},
		{"set, the pod has not restarted", "60", []string{"0"}, true, "0"},
		{"set, absent", "60", nil, true, ""},
		{"set, another value", "60", []string{"300"}, true, "300"},
		{"two values", "60", []string{"60", "90"}, true, "60 | 90"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, diverged := compareWriteTimeout(tt.want, tt.live)
			if diverged != tt.diverged {
				t.Fatalf("diverged = %v, want %v (%+v)", diverged, tt.diverged, d)
			}
			if !diverged {
				return
			}
			if d.Attribute != startupAttrWriteTimeout || d.Want != tt.want || d.Got != tt.got {
				t.Errorf("divergence = %+v, want {%s %q %q}", d, startupAttrWriteTimeout, tt.want, tt.got)
			}
		})
	}
}

// The cluster-level report: StartupConfigConverged on the SlapdCluster, in the
// shape and under the rules of the SlapdDatabase's (ADR-034 amendments of
// 2026-10-15 and 2026-12-06). An unread pod is never evidence.
func TestAggregateClusterStartupConfigConverged(t *testing.T) {
	ok := func(pod string) startupConfigObservation {
		return startupConfigObservation{pod: pod, assessed: true}
	}
	bad := func(pod, want, got string) startupConfigObservation {
		return startupConfigObservation{pod: pod, assessed: true, diverged: []startupAttrDivergence{
			{Attribute: startupAttrWriteTimeout, Want: want, Got: got},
		}}
	}
	unread := func(pod string) startupConfigObservation { return startupConfigObservation{pod: pod} }

	tests := []struct {
		name       string
		want       string
		problem    string
		results    []startupConfigObservation
		wantStatus metav1.ConditionStatus
		wantReason string
		wantInMsg  []string
		wantNotMsg []string
	}{
		{
			name:       "nothing declared and nothing read",
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonNoStartupOnlyAttributes,
			wantInMsg:  []string{"this cluster"},
			wantNotMsg: []string{"database", overlaySyncprov},
		},
		{
			name:       "nothing declared, none present",
			results:    []startupConfigObservation{ok(testPod0), ok(testPod1)},
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonNoStartupOnlyAttributes,
			wantInMsg:  []string{"2 pod(s)"},
		},
		{
			name:       "declared and in force everywhere",
			want:       "60",
			results:    []startupConfigObservation{ok(testPod0), ok(testPod1), ok("slapd-readonly-0")},
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonConverged,
			wantInMsg:  []string{"3 pod(s)"},
		},
		{
			name: "declared, one pod has not restarted, one unread",
			want: "60",
			results: []startupConfigObservation{
				ok(testPod0), bad(testPod1, "60", "0"), unread(testPod2),
			},
			wantStatus: metav1.ConditionFalse,
			wantReason: reasonRestartRequired,
			wantInMsg:  []string{testPod1, "olcWriteTimeout", `"60"`, testPod2, msgNotAssessed},
			wantNotMsg: []string{testPod0 + " (", overlaySyncprov},
		},
		{
			name:       "declared, no pod readable: unknown, never False",
			want:       "60",
			results:    []startupConfigObservation{unread(testPod0), unread(testPod1)},
			wantStatus: metav1.ConditionUnknown,
			wantReason: reasonNoReachablePod,
			wantInMsg:  []string{testPod0, testPod1},
			wantNotMsg: []string{overlaySyncprov},
		},
		{
			name:       "cleared, a pod still runs the old value",
			results:    []startupConfigObservation{ok(testPod0), bad(testPod1, "", "60")},
			wantStatus: metav1.ConditionFalse,
			wantReason: reasonRestartRequired,
			wantInMsg:  []string{testPod1, "<absent>"},
		},
		{
			name:       "a value that cannot be written is reported even when every pod matches",
			problem:    "spec.tuning.writeTimeout 500ms is not a whole number of seconds",
			results:    []startupConfigObservation{ok(testPod0)},
			wantStatus: metav1.ConditionFalse,
			wantReason: reasonWriteTimeoutNotUsable,
			wantInMsg:  []string{"500ms"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, reason, msg := aggregateClusterStartupConfigConverged(tt.want, tt.problem, tt.results)
			if status != tt.wantStatus {
				t.Errorf("status = %v, want %v (msg: %s)", status, tt.wantStatus, msg)
			}
			if reason != tt.wantReason {
				t.Errorf("reason = %q, want %q (msg: %s)", reason, tt.wantReason, msg)
			}
			for _, sub := range tt.wantInMsg {
				if !strings.Contains(msg, sub) {
					t.Errorf("message %q does not contain %q", msg, sub)
				}
			}
			for _, sub := range tt.wantNotMsg {
				if strings.Contains(msg, sub) {
					t.Errorf("message %q must not contain %q", msg, sub)
				}
			}
		})
	}
}

// The operator never puts olcWriteTimeout on the wire (ADR-034 R2): a live
// modify of it hangs slapd 2.7. Refused before the connection, in both verbs.
func TestTheGuardRefusesOlcWriteTimeout(t *testing.T) {
	for _, name := range []string{"olcWriteTimeout", "olcwritetimeout", "OLCWRITETIMEOUT"} {
		if got := startupOnlyAttrViolation([]string{"olcToolThreads", name}); got != name {
			t.Errorf("startupOnlyAttrViolation(%q) = %q, want it refused", name, got)
		}
	}

	conn := &recordingLDAPWriter{}
	mod := ldap.NewModifyRequest("cn=config", nil)
	mod.Replace("olcWriteTimeout", []string{"60"})
	if err := guardedModify(conn, mod); err == nil {
		t.Error("guardedModify sent a replace of olcWriteTimeout")
	}
	del := ldap.NewModifyRequest("cn=config", nil)
	del.Delete("olcWriteTimeout", nil)
	if err := guardedModify(conn, del); err == nil {
		t.Error("guardedModify sent a delete of olcWriteTimeout")
	}
	if conn.modifies != 0 {
		t.Errorf("%d request(s) reached the connection, want 0", conn.modifies)
	}
}

type recordingLDAPWriter struct{ modifies, adds int }

func (w *recordingLDAPWriter) Modify(*ldap.ModifyRequest) error { w.modifies++; return nil }
func (w *recordingLDAPWriter) Add(*ldap.AddRequest) error       { w.adds++; return nil }
