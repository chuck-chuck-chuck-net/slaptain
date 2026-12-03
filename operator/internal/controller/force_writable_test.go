package controller

import (
	"strings"
	"testing"
)

// ADR-036 decision 5 and its amendment of 2026-12-03: what a SlapdForceWritable
// does with the pods it finds held at honour time.
func TestDecideForceWritable(t *testing.T) {
	const own = 1
	ownLater := gateCSN("20261203120000", own)
	otherSID := gateCSN("20261203120000", 2)
	held := func(ev authorshipEvidence) forceTarget {
		ev.OwnSID = own
		return forceTarget{Database: testDBName, Pod: testPod0, Evidence: ev}
	}
	clean := held(authorshipEvidence{
		LocalWitnesses: []witnessReading{answered(testPod1, otherSID), {Name: testPod2}},
		Sites:          []siteReadings{{Site: testSite2}},
	})
	contradictedRemotely := held(authorshipEvidence{
		Sites: []siteReadings{{Site: testSite2, Pods: []witnessReading{answered("site-2 a", ownLater)}}},
	})
	contradictedLocally := held(authorshipEvidence{Local: []string{ownLater}})
	contradictedByReadOnly := held(authorshipEvidence{ReadOnly: []witnessReading{answered("slapd-readonly-0", ownLater)}})
	unparseable := held(authorshipEvidence{LocalWitnesses: []witnessReading{answered(testPod1, "garbage")}})
	unansweredIsNoEvidence := held(authorshipEvidence{
		LocalWitnesses: []witnessReading{{Name: testPod1, ContextCSN: []string{ownLater}}},
	})

	cases := []struct {
		name       string
		assertion  string
		held       []forceTarget
		honour     bool
		reason     string
		messageHas string
	}{
		{"nothing held is refused, whatever the assertion", assertionAcceptHistoryLoss, nil, false, forceReasonNothingHeld, ""},
		{"nothing held, genesis spelling", assertionNoPriorHistory, nil, false, forceReasonNothingHeld, ""},
		{"loss accepted is honoured with unreachable witnesses", assertionAcceptHistoryLoss,
			[]forceTarget{clean}, true, forceReasonHonoured, ""},
		{"loss accepted is honoured even against a remembered history", assertionAcceptHistoryLoss,
			[]forceTarget{contradictedRemotely}, true, forceReasonHonoured, ""},
		{"no prior history, nobody remembers any: honoured", assertionNoPriorHistory,
			[]forceTarget{clean}, true, forceReasonHonoured, ""},
		{"no prior history, contradicted by a remote pod", assertionNoPriorHistory,
			[]forceTarget{clean, contradictedRemotely}, false, forceReasonContradicted, "site-2 a"},
		{"no prior history, contradicted by the pod's own copy", assertionNoPriorHistory,
			[]forceTarget{contradictedLocally}, false, forceReasonContradicted, testPod0},
		{"no prior history, contradicted by a read-only pod", assertionNoPriorHistory,
			[]forceTarget{contradictedByReadOnly}, false, forceReasonContradicted, "slapd-readonly-0"},
		{"a witness that did not answer contradicts nothing", assertionNoPriorHistory,
			[]forceTarget{unansweredIsNoEvidence}, true, forceReasonHonoured, ""},
		{"no prior history, an unreadable vector is doubt and refuses", assertionNoPriorHistory,
			[]forceTarget{unparseable}, false, forceReasonContradicted, "unreadable"},
		{"an unknown assertion is refused", "Whatever",
			[]forceTarget{clean}, false, forceReasonUnknownAssertion, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decideForceWritable(tc.assertion, tc.held, nil)
			if got.Honour != tc.honour || got.Reason != tc.reason {
				t.Fatalf("decideForceWritable = %+v, want honour=%v reason=%s", got, tc.honour, tc.reason)
			}
			if tc.messageHas != "" && !strings.Contains(got.Message, tc.messageHas) {
				t.Errorf("message %q does not name %q", got.Message, tc.messageHas)
			}
		})
	}
}

// A read-write pod that cannot be read is not assessed: it is not released,
// it does not stop the others, and the decision says so, so that a copy held
// there visibly stays held.
func TestDecideForceWritableNamesUnassessedPods(t *testing.T) {
	held := []forceTarget{{Database: testDBName, Pod: testPod0, Evidence: authorshipEvidence{OwnSID: 1}}}
	got := decideForceWritable(assertionAcceptHistoryLoss, held, []string{testPod1})
	if !got.Honour || !strings.Contains(got.Message, testPod1) {
		t.Errorf("honoured with an unreadable pod = %+v, want honoured naming %s", got, testPod1)
	}
	got = decideForceWritable(assertionAcceptHistoryLoss, nil, []string{testPod1})
	if got.Reason != forceReasonNothingHeld || !strings.Contains(got.Message, testPod1) {
		t.Errorf("nothing readable held = %+v, want NothingHeld naming %s", got, testPod1)
	}
}
