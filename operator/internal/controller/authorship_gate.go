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
