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
	"fmt"
	"reflect"
	"testing"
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
