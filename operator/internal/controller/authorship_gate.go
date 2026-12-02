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
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The authorship gate's decision (ADR-036 decisions 2 and 3, as amended
// 2026-12-02).
//
// A pod rebuilt under its old serverID s must not take a local write before
// its own history is back: one write makes its cookie claim it is current for
// s, and every provider then suppresses exactly the entries it is missing. So
// a database is born read-only, and this decides when it may be released.
//
// Release when every witness has answered and none reports a contextCSN for s
// above the local one. A witness is a copy of the data that may remember
// entries authored under s. Who counts is the caller's to assemble, because it
// needs the API server; the rules it follows are in the ADR amendment and are
// restated on the types below.
//
// Pure: no I/O, no clock. The release is written by the caller on the same
// LDAP connection that read the local value, which is what binds a verdict to
// the database incarnation it describes.

// Hold reasons, surfaced on the AuthorshipRecovered condition.
const (
	// authorshipReasonBehind: a witness remembers a later write under s than
	// this pod holds. Positive evidence, so it is reported first.
	authorshipReasonBehind = "Behind"
	// authorshipReasonIncomplete: a witness could not be asked. Absence of
	// evidence is never evidence (the rule behind CSNQueriesIncomplete).
	authorshipReasonIncomplete = "WitnessesMissing"
	// authorshipReasonNoServerID: the caller has no serverID for the pod, so
	// there is nothing to compare. Never expected; held rather than guessed.
	authorshipReasonNoServerID = "NoServerID"
)

// witnessReading is one copy of a database the gate asked for its contextCSN.
//
// Answered with an empty ContextCSN is a real answer: the database does not
// exist there (noSuchObject) or has no contextCSN yet, and either way that copy
// holds nothing for s. A failed dial, bind or search is Answered=false.
type witnessReading struct {
	Name       string
	Answered   bool
	ContextCSN []string
}

// siteReadings is every pod of one declared remote site the gate asked. A site
// is complete when at least one pod answered (decision 3: the unit is the
// site), and it is compared on the maximum over the pods that did. A site
// whose discovery found no pod has an empty Pods and is missing.
type siteReadings struct {
	Site string
	Pods []witnessReading
}

// authorshipEvidence is everything the gate decides from, for one database on
// one pod.
type authorshipEvidence struct {
	// OwnSID is the pod's serverID.
	OwnSID int
	// Local is the pod's own contextCSN vector for the database, read on the
	// connection the release will be written on.
	Local []string
	// LocalWitnesses are the other read-write ordinals below spec.replicas
	// whose data PVC exists. Every one must answer.
	LocalWitnesses []witnessReading
	// Sites are the declared remote sites.
	Sites []siteReadings
	// ReadOnly are the cluster's read-only pods: positive evidence only. One
	// reporting a later value holds; one that did not answer never does.
	ReadOnly []witnessReading
}

// authorshipVerdict is the gate's answer. Held is Release=false with a Reason;
// WaitingFor/ReportedBy are set when a witness is ahead, Missing lists the
// witnesses (local pod names, then site names) that could not be asked.
type authorshipVerdict struct {
	Release    bool
	Reason     string
	WaitingFor string
	ReportedBy string
	Missing    []string
}

// decideAuthorship applies the release condition.
func decideAuthorship(ev authorshipEvidence) authorshipVerdict {
	if ev.OwnSID <= 0 {
		return authorshipVerdict{Reason: authorshipReasonNoServerID}
	}
	local, _ := sidValue(ev.Local, ev.OwnSID)

	var v authorshipVerdict
	// consider records a witness's value for s if it is above both the local
	// value and anything already seen. Fixed-width CSNs order as strings.
	consider := func(name, value string) {
		if value > local && value > v.WaitingFor {
			v.WaitingFor, v.ReportedBy = value, name
		}
	}

	for _, w := range ev.LocalWitnesses {
		value, ok := sidValue(w.ContextCSN, ev.OwnSID)
		if !w.Answered || !ok {
			v.Missing = append(v.Missing, w.Name)
			continue
		}
		consider(w.Name, value)
	}

	for _, site := range ev.Sites {
		complete := false
		for _, w := range site.Pods {
			value, ok := sidValue(w.ContextCSN, ev.OwnSID)
			if !w.Answered || !ok {
				continue
			}
			complete = true
			consider(w.Name, value)
		}
		if !complete {
			v.Missing = append(v.Missing, site.Site)
		}
	}

	for _, w := range ev.ReadOnly {
		if value, ok := sidValue(w.ContextCSN, ev.OwnSID); w.Answered && ok {
			consider(w.Name, value)
		}
	}

	switch {
	case v.WaitingFor != "":
		v.Reason = authorshipReasonBehind
	case len(v.Missing) > 0:
		v.Reason = authorshipReasonIncomplete
	default:
		v.Release = true
	}
	return v
}

// sidValue returns the highest value in a contextCSN vector carrying serverID
// sid ("" when none does). ok is false when any value does not parse: a
// garbled vector is unreadable evidence, and treating it as "holds nothing for
// s" would release on a reading that could not be read.
func sidValue(csns []string, sid int) (string, bool) {
	best := ""
	for _, c := range csns {
		s, ok := csnSID(c)
		if !ok {
			return "", false
		}
		if s == sid && c > best {
			best = c
		}
	}
	return best, true
}

// ── What to write, and what to say ──────────────────────────────────────────

// conditionAuthorshipRecovered is the SlapdDatabase condition naming the pods
// whose data database is held read-only (ADR-036 decision 7, as amended).
const conditionAuthorshipRecovered = "AuthorshipRecovered"

// Condition reasons.
const (
	authorshipCondHeld        = "Held"
	authorshipCondNotAssessed = "NotAssessed"
	authorshipCondRecovered   = "Recovered"
)

// readOnlyWrite decides the value to write to a data database's olcReadOnly
// on a read-write pod, or "" for no write. It is the attribute's only writer,
// so ADR-010's consumer-only mode and ADR-036's gate compose as one predicate:
//
//	desired TRUE  ⇔  consumerOnly  ∨  (current = TRUE  ∧  ¬released)
//
// olcReadOnly is itself the gate's state. A database is born TRUE (the ADD,
// the init container's stamp, the restore Job's stamp) and released here, once,
// by writing FALSE; release is one-way (decision 4), so FALSE or unset means
// released and is never re-gated, and FALSE is never written over FALSE.
//
// verdict is nil when the gate was not evaluated this pass, which changes
// nothing.
func readOnlyWrite(consumerOnly bool, current string, verdict *authorshipVerdict) string {
	held := strings.EqualFold(current, olcTrue)
	switch {
	case consumerOnly && !held:
		return olcTrue
	case consumerOnly:
		return ""
	case held && verdict != nil && verdict.Release:
		return olcFalse
	default:
		return ""
	}
}

// authorshipCondition renders this pass's holds as the AuthorshipRecovered
// condition. unassessed names read-write pods whose olcReadOnly could not be
// read this pass: they never count toward True (ADR-025's rule), and a
// positive hold elsewhere is reported first.
func authorshipCondition(holds []ldapv1alpha1.AuthorshipHold, unassessed []string) metav1.Condition {
	cond := metav1.Condition{
		Type:               conditionAuthorshipRecovered,
		LastTransitionTime: metav1.Now(),
	}
	var notAssessed string
	if len(unassessed) > 0 {
		notAssessed = fmt.Sprintf("not assessed this pass: %s", strings.Join(unassessed, ", "))
	}
	switch {
	case len(holds) > 0:
		parts := make([]string, 0, len(holds)+1)
		for _, h := range holds {
			parts = append(parts, describeHold(h))
		}
		if notAssessed != "" {
			parts = append(parts, notAssessed)
		}
		cond.Status = metav1.ConditionFalse
		cond.Reason = authorshipCondHeld
		cond.Message = "read-only until the pod's own history is back (ADR-036): " +
			strings.Join(parts, "; ")
	case notAssessed != "":
		cond.Status = metav1.ConditionUnknown
		cond.Reason = authorshipCondNotAssessed
		cond.Message = notAssessed
	default:
		cond.Status = metav1.ConditionTrue
		cond.Reason = authorshipCondRecovered
		cond.Message = "no read-write pod is held read-only"
	}
	return cond
}

func describeHold(h ldapv1alpha1.AuthorshipHold) string {
	s := fmt.Sprintf("%s (serverID %d): %s", h.Pod, h.ServerID, h.Reason)
	if h.WaitingFor != "" {
		s += fmt.Sprintf(", waiting for %s reported by %s", h.WaitingFor, h.ReportedBy)
	}
	if len(h.Missing) > 0 {
		s += fmt.Sprintf(", could not ask %s", strings.Join(h.Missing, ", "))
	}
	return s
}
