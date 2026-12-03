/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// gateCSN spells a contextCSN value the way slapd writes one: a timestamp,
// then the serverID as three hex digits.
func gateCSN(ts string, sid int) string {
	return fmt.Sprintf("%s.000000Z#000000#%03x#000000", ts, sid)
}

func answered(name string, csns ...string) witnessReading {
	return witnessReading{Name: name, Answered: true, ContextCSN: csns}
}

func unanswered(name string) witnessReading {
	return witnessReading{Name: name}
}

// The table is ADR-036 decisions 2 and 3 as amended on 2026-12-02. It is
// written before the predicate, and its first half is positive controls that
// must RELEASE: a gate that holds everything is a total write outage and must
// not pass.
func TestDecideAuthorship(t *testing.T) {
	const own = 0x011 // site 1, pod 0 (ADR-028 hex stride)
	const peer = 0x012
	const remote = 0x001

	early := gateCSN("20261201100000", own)
	late := gateCSN("20261201120000", own)
	later := gateCSN("20261201130000", own)

	cases := []struct {
		name string
		ev   authorshipEvidence
		want authorshipVerdict
	}{
		// ── Release ─────────────────────────────────────────────────────────
		{
			name: "green-field: no witness at all releases",
			ev:   authorshipEvidence{OwnSID: own},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "every pod of a single site lost: witnesses answer and hold nothing for this sid",
			ev: authorshipEvidence{
				OwnSID:         own,
				LocalWitnesses: []witnessReading{answered(testPod1), answered(testPod2)},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "witnesses hold only OTHER sids, however new",
			ev: authorshipEvidence{
				OwnSID: own,
				Local:  []string{early},
				LocalWitnesses: []witnessReading{
					answered(testPod1, early, gateCSN("20261202000000", peer)),
				},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "witness equal on this sid releases: the history is back",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{late},
				LocalWitnesses: []witnessReading{answered(testPod1, late)},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "witness behind on this sid releases",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{late},
				LocalWitnesses: []witnessReading{answered(testPod1, early)},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "a remote site is complete with ONE answering pod",
			ev: authorshipEvidence{
				OwnSID: own,
				Local:  []string{late},
				Sites: []siteReadings{{
					Site: testSite1,
					Pods: []witnessReading{unanswered("site-1/slapd-0"), answered("site-1/slapd-1", late)},
				}},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "a remote pod without the database (noSuchObject) has answered, empty",
			ev: authorshipEvidence{
				OwnSID: own,
				Sites:  []siteReadings{{Site: testSite1, Pods: []witnessReading{answered("site-1/slapd-0")}}},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "an unreachable read-only pod never holds",
			ev: authorshipEvidence{
				OwnSID:   own,
				Local:    []string{late},
				ReadOnly: []witnessReading{unanswered("slapd-readonly-0")},
			},
			want: authorshipVerdict{Release: true},
		},
		{
			name: "a read-only pod behind on this sid releases",
			ev: authorshipEvidence{
				OwnSID:   own,
				Local:    []string{late},
				ReadOnly: []witnessReading{answered("slapd-readonly-0", early)},
			},
			want: authorshipVerdict{Release: true},
		},

		// ── Hold: positive evidence ─────────────────────────────────────────
		{
			name: "the defect itself: a rebuilt empty pod, a witness remembers its writes",
			ev: authorshipEvidence{
				OwnSID:         own,
				LocalWitnesses: []witnessReading{answered(testPod1, late, gateCSN("20261201110000", peer))},
			},
			want: authorshipVerdict{Reason: authorshipReasonBehind, WaitingFor: late, ReportedBy: testPod1},
		},
		{
			name: "partially caught up: still behind one witness",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{early},
				LocalWitnesses: []witnessReading{answered(testPod1, early), answered(testPod2, late)},
			},
			want: authorshipVerdict{Reason: authorshipReasonBehind, WaitingFor: late, ReportedBy: testPod2},
		},
		{
			name: "waits for the HIGHEST value any witness reports",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{early},
				LocalWitnesses: []witnessReading{answered(testPod1, late)},
				Sites:          []siteReadings{{Site: testSite1, Pods: []witnessReading{answered("site-1/slapd-0", later)}}},
			},
			want: authorshipVerdict{Reason: authorshipReasonBehind, WaitingFor: later, ReportedBy: "site-1/slapd-0"},
		},
		{
			name: "a remote site compares on the max over the pods that answered",
			ev: authorshipEvidence{
				OwnSID: own,
				Local:  []string{early},
				Sites: []siteReadings{{
					Site: testSite1,
					Pods: []witnessReading{answered("site-1/slapd-0", early), answered("site-1/slapd-1", late)},
				}},
			},
			want: authorshipVerdict{Reason: authorshipReasonBehind, WaitingFor: late, ReportedBy: "site-1/slapd-1"},
		},
		{
			name: "a read-only pod ahead on this sid holds",
			ev: authorshipEvidence{
				OwnSID:   own,
				Local:    []string{early},
				ReadOnly: []witnessReading{answered("slapd-readonly-0", late)},
			},
			want: authorshipVerdict{Reason: authorshipReasonBehind, WaitingFor: late, ReportedBy: "slapd-readonly-0"},
		},

		// ── Hold: incomplete evidence ───────────────────────────────────────
		{
			name: "a local witness that did not answer holds",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{late},
				LocalWitnesses: []witnessReading{answered(testPod1, late), unanswered(testPod2)},
			},
			want: authorshipVerdict{Reason: authorshipReasonIncomplete, Missing: []string{testPod2}},
		},
		{
			name: "a declared site with no answering pod holds",
			ev: authorshipEvidence{
				OwnSID: own,
				Local:  []string{late},
				Sites: []siteReadings{
					{Site: testSite1, Pods: []witnessReading{answered("site-1/slapd-0", gateCSN("20261201120000", remote))}},
					{Site: "site-3", Pods: []witnessReading{unanswered("site-3/slapd-0"), unanswered("site-3/slapd-1")}},
				},
			},
			want: authorshipVerdict{Reason: authorshipReasonIncomplete, Missing: []string{"site-3"}},
		},
		{
			name: "a declared site whose discovery found no pod holds",
			ev: authorshipEvidence{
				OwnSID: own,
				Sites:  []siteReadings{{Site: testSite2}},
			},
			want: authorshipVerdict{Reason: authorshipReasonIncomplete, Missing: []string{testSite2}},
		},
		{
			name: "an unparseable value is unreadable evidence, not an empty answer",
			ev: authorshipEvidence{
				OwnSID:         own,
				Local:          []string{late},
				LocalWitnesses: []witnessReading{answered(testPod1, "garbage")},
			},
			want: authorshipVerdict{Reason: authorshipReasonIncomplete, Missing: []string{testPod1}},
		},
		{
			name: "behind AND incomplete: says both, behind first",
			ev: authorshipEvidence{
				OwnSID:         own,
				LocalWitnesses: []witnessReading{answered(testPod1, late), unanswered(testPod2)},
				Sites:          []siteReadings{{Site: testSite2}},
			},
			want: authorshipVerdict{
				Reason: authorshipReasonBehind, WaitingFor: late, ReportedBy: testPod1,
				Missing: []string{testPod2, testSite2},
			},
		},
		{
			name: "no serverID: nothing to compare, hold",
			ev:   authorshipEvidence{OwnSID: 0},
			want: authorshipVerdict{Reason: authorshipReasonNoServerID},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decideAuthorship(tc.ev)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("decideAuthorship()\n got  %+v\n want %+v", got, tc.want)
			}
		})
	}
}

// readOnlyWrite is the one writer of olcReadOnly (ADR-036 Consequences, "one
// predicate in one place"): consumer-only is always read-only, a peer-mode
// database is read-only only while it is held, and release is one-way.
func TestReadOnlyWrite(t *testing.T) {
	release := &authorshipVerdict{Release: true}
	hold := &authorshipVerdict{Reason: authorshipReasonBehind}

	cases := []struct {
		name         string
		consumerOnly bool
		current      string
		verdict      *authorshipVerdict
		want         string
	}{
		{"consumer-only, unset: made read-only", true, "", nil, olcTrue},
		{"consumer-only, FALSE: made read-only (demotion)", true, olcFalse, nil, olcTrue},
		{"consumer-only, already TRUE: nothing", true, olcTrue, nil, ""},
		{"consumer-only is never released by the gate", true, olcTrue, release, ""},
		{"peer, held, gate releases: FALSE", false, olcTrue, release, olcFalse},
		{"peer, held, gate holds: nothing", false, olcTrue, hold, ""},
		{"peer, held, not assessed this pass: nothing", false, olcTrue, nil, ""},
		{"peer, held, lower-case value still counts as held", false, "true", release, olcFalse},
		// One-way: a released database is never re-gated, whatever a verdict
		// would say, and FALSE is never written redundantly.
		{"peer, released (FALSE): nothing, even on a hold", false, olcFalse, hold, ""},
		{"peer, released (unset): nothing", false, "", release, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := readOnlyWrite(tc.consumerOnly, tc.current, tc.verdict); got != tc.want {
				t.Errorf("readOnlyWrite(%v, %q, %+v) = %q, want %q",
					tc.consumerOnly, tc.current, tc.verdict, got, tc.want)
			}
		})
	}
}

func TestAuthorshipCondition(t *testing.T) {
	held := ldapv1alpha1.AuthorshipHold{
		Pod: testPod0, Ordinal: 0, ServerID: 1, Reason: authorshipReasonBehind,
		WaitingFor: "20261203000000.000000Z#000000#001#000000", ReportedBy: testPod1,
	}
	missing := ldapv1alpha1.AuthorshipHold{
		Pod: testPod2, Ordinal: 2, ServerID: 3, Reason: authorshipReasonIncomplete,
		Missing: []string{testPod1, testSite2},
	}

	cases := []struct {
		name       string
		holds      []ldapv1alpha1.AuthorshipHold
		unassessed []string
		status     metav1.ConditionStatus
		reason     string
		mentions   []string
	}{
		{"nothing held", nil, nil, metav1.ConditionTrue, authorshipCondRecovered, nil},
		{"a pod behind names pod, serverID, target and witness",
			[]ldapv1alpha1.AuthorshipHold{held}, nil, metav1.ConditionFalse, authorshipCondHeld,
			[]string{testPod0, "serverID 1", held.WaitingFor, testPod1}},
		{"a pod missing witnesses names them",
			[]ldapv1alpha1.AuthorshipHold{missing}, nil, metav1.ConditionFalse, authorshipCondHeld,
			[]string{testPod2, testPod1, testSite2}},
		{"held wins over unassessed, and still names the unassessed",
			[]ldapv1alpha1.AuthorshipHold{held}, []string{testPod2}, metav1.ConditionFalse, authorshipCondHeld,
			[]string{testPod0, testPod2}},
		// Unreadable evidence never counts toward True (ADR-025's rule).
		{"nothing held but a pod unassessed: Unknown, naming it",
			nil, []string{testPod2}, metav1.ConditionUnknown, authorshipCondNotAssessed,
			[]string{testPod2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := authorshipCondition(tc.holds, tc.unassessed)
			if c.Type != conditionAuthorshipRecovered || c.Status != tc.status || c.Reason != tc.reason {
				t.Fatalf("got %s=%s/%s, want %s=%s/%s (message %q)",
					c.Type, c.Status, c.Reason, conditionAuthorshipRecovered, tc.status, tc.reason, c.Message)
			}
			for _, m := range tc.mentions {
				if !strings.Contains(c.Message, m) {
					t.Errorf("message %q does not mention %q", c.Message, m)
				}
			}
		})
	}
}

// heldOrdinals feeds the write endpoint: any database of THIS cluster holding
// a pod read-only takes that pod out of the writer rotation.
func TestHeldOrdinals(t *testing.T) {
	db := func(cluster string, ordinals ...int32) ldapv1alpha1.SlapdDatabase {
		var d ldapv1alpha1.SlapdDatabase
		d.Spec.ClusterRef = cluster
		for _, o := range ordinals {
			d.Status.AuthorshipHolds = append(d.Status.AuthorshipHolds, ldapv1alpha1.AuthorshipHold{Ordinal: o})
		}
		return d
	}
	got := heldOrdinals([]ldapv1alpha1.SlapdDatabase{
		db("slapd", 0), db("slapd", 2), db("slapd"), db("other", 1),
	}, "slapd")
	want := map[int32]bool{0: true, 2: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("heldOrdinals = %v, want %v (another cluster's hold must not count)", got, want)
	}
}

// A witness without the database, or with an empty one, answers noSuchObject
// and holds nothing; any other failure is no answer at all, and holds.
func TestWitnessFrom(t *testing.T) {
	noSuch := fmt.Errorf("search contextCSN: %w", ldap.NewError(ldap.LDAPResultNoSuchObject, errors.New("no such object")))
	refused := fmt.Errorf("dial: %w", errors.New("connection refused"))
	busy := fmt.Errorf("search: %w", ldap.NewError(ldap.LDAPResultBusy, errors.New("busy")))
	csns := []string{gateCSN("20261203000000", 1)}

	cases := []struct {
		name string
		csns []string
		err  error
		want witnessReading
	}{
		{"a vector", csns, nil, witnessReading{Name: "w", Answered: true, ContextCSN: csns}},
		{"noSuchObject, wrapped, is an empty answer", nil, noSuch, witnessReading{Name: "w", Answered: true}},
		{"a refused dial is no answer", nil, refused, witnessReading{Name: "w"}},
		{"any other LDAP error is no answer", nil, busy, witnessReading{Name: "w"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := witnessFrom("w", tc.csns, tc.err); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("witnessFrom = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A witness that does not serve the database's suffix holds no history for it:
// on a mesh, a database being added exists at one site before the others, and
// there its replication identity does not exist either, so the bind could not
// tell this case from a wrong password (ADR-036 amendment of 2026-12-03).
func TestServesSuffix(t *testing.T) {
	const suffix = "dc=hotadd,dc=test"
	cases := []struct {
		name     string
		contexts []string
		want     bool
	}{
		{"served", []string{sfxA, suffix}, true},
		{"served, spelled differently", []string{"DC=HotAdd, dc=Test"}, true},
		{"not served", []string{sfxA}, false},
		{"a parent suffix is a different database", []string{"dc=test"}, false},
		{"a child suffix is a different database", []string{"dc=sub,dc=hotadd,dc=test"}, false},
		{"nothing served", nil, false},
		{"an unparseable context is skipped, the match still counts", []string{"not a dn", suffix}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := servesSuffix(tc.contexts, suffix); got != tc.want {
				t.Errorf("servesSuffix(%q) = %v, want %v", tc.contexts, got, tc.want)
			}
		})
	}
}
