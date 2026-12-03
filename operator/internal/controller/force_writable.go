package controller

import (
	"fmt"
	"strings"
)

// The SlapdForceWritable decision (ADR-036 decision 5). Pure; the reconciler
// that gathers its inputs and writes its outcome is force_writable_controller.go.

const (
	assertionNoPriorHistory    = "NoPriorHistory"
	assertionAcceptHistoryLoss = "AcceptHistoryLoss"

	forceReasonHonoured         = "Honoured"
	forceReasonNothingHeld      = "NothingHeld"
	forceReasonContradicted     = "Contradicted"
	forceReasonUnknownAssertion = "UnknownAssertion"
)

// forceTarget is one held database on one pod, with the evidence the gate
// read for it at honour time.
type forceTarget struct {
	Database string
	Pod      string
	Evidence authorshipEvidence
	Verdict  authorshipVerdict
}

type forceDecision struct {
	Honour  bool
	Reason  string
	Message string
}

// decideForceWritable decides a request from the pods held at honour time.
// unassessed names the copies that could not be read: they are not released
// and do not stop the others, and the message says so.
//
// Nothing held refuses: the request is one-shot, and one that waited for a
// hold would be the standing permission decision 5 rejects. AcceptHistoryLoss
// is uncheckable by nature and honoured. NoPriorHistory is checked: any copy
// that answered with a contextCSN under the serverID of a pod being released,
// that pod's own included, contradicts it, and the whole request is refused.
func decideForceWritable(assertion string, held []forceTarget, unassessed []string) forceDecision {
	if assertion != assertionNoPriorHistory && assertion != assertionAcceptHistoryLoss {
		return forceDecision{Reason: forceReasonUnknownAssertion,
			Message: fmt.Sprintf("assertion %q is neither %s nor %s",
				assertion, assertionNoPriorHistory, assertionAcceptHistoryLoss)}
	}
	if len(held) == 0 {
		return forceDecision{Reason: forceReasonNothingHeld,
			Message: "no read-write pod of the named databases was held read-only at honour time; " +
				"this request is spent and released nothing" + unassessedNote(unassessed)}
	}
	if assertion == assertionNoPriorHistory {
		var seen []string
		for _, t := range held {
			for _, h := range remembered(t) {
				seen = append(seen, fmt.Sprintf("%s (%s on %s)", h, t.Database, t.Pod))
			}
		}
		if len(seen) > 0 {
			return forceDecision{Reason: forceReasonContradicted,
				Message: "NoPriorHistory is contradicted: " + strings.Join(seen, "; ") +
					" remember writes under the serverID of a pod it would release. " +
					"If that history is to be discarded, say so with AcceptHistoryLoss"}
		}
	}
	return forceDecision{Honour: true, Reason: forceReasonHonoured,
		Message: fmt.Sprintf("%s: released %d held database copies", assertion, len(held)) +
			unassessedNote(unassessed)}
}

func unassessedNote(unassessed []string) string {
	if len(unassessed) == 0 {
		return ""
	}
	return "; not assessed, because they could not be read, and still held if they were: " +
		strings.Join(unassessed, ", ")
}

// remembered names every copy that answered with a contextCSN under the held
// pod's own serverID, and the value.
func remembered(t forceTarget) []string {
	ev := t.Evidence
	var out []string
	note := func(name string, csns []string) {
		v, ok := sidValue(csns, ev.OwnSID)
		switch {
		case !ok:
			// A vector that does not parse may hold the serverID: doubt
			// contradicts an assertion that has to be true.
			out = append(out, name+" with an unreadable contextCSN")
		case v != "":
			out = append(out, name+" at "+v)
		}
	}
	note(t.Pod, ev.Local)
	for _, w := range ev.LocalWitnesses {
		if w.Answered {
			note(w.Name, w.ContextCSN)
		}
	}
	for _, site := range ev.Sites {
		for _, w := range site.Pods {
			if w.Answered {
				note(w.Name, w.ContextCSN)
			}
		}
	}
	for _, w := range ev.ReadOnly {
		if w.Answered {
			note(w.Name, w.ContextCSN)
		}
	}
	return out
}
