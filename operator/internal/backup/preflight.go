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

package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"
)

// The restore preflight runs in a Job (ADR-014 amendment 2026-12-14, decision
// 3) and reports through its container's termination message, which the kubelet
// caps at 4096 bytes. PreflightResult is that message.

const (
	// PreflightPass is the verdict of a source that may be restored.
	PreflightPass = "pass"
	// PreflightFail is the verdict of a source that must not be.
	PreflightFail = "fail"

	// maxPreflightReason bounds the reason in bytes. JSON escapes a byte into
	// at most six, so the encoded result stays below the termination
	// message's limit whatever the reason holds.
	maxPreflightReason = 512
)

// PreflightResult is the preflight Job's verdict on one restore source.
type PreflightResult struct {
	Verdict string `json:"verdict"`
	// Reason is the refusal, empty on a pass.
	Reason string `json:"reason,omitempty"`
	// Part is the set's part the refusal is about, when it is about one.
	Part string `json:"part,omitempty"`
	// Entries is the manifest's entry count; 0 for a single object, which
	// records none.
	Entries int64 `json:"entries,omitempty"`
	// Verified is true for a backup set checked against its manifest, false
	// for a single-object backup from before sets.
	Verified bool `json:"verified"`
}

// PartError is a refusal about one part of a set.
type PartError struct {
	Part string
	Err  error
}

func (e *PartError) Error() string { return e.Err.Error() }
func (e *PartError) Unwrap() error { return e.Err }

// FailingPart names the part err is about, or "".
func FailingPart(err error) string {
	if pe, ok := errors.AsType[*PartError](err); ok {
		return pe.Part
	}
	return ""
}

// NewPreflightResult turns what Preflight returned into the Job's verdict.
func NewPreflightResult(verified bool, entries int64, err error) PreflightResult {
	if err != nil {
		return PreflightResult{Verdict: PreflightFail, Reason: truncateUTF8(err.Error(), maxPreflightReason), Part: FailingPart(err)}
	}
	return PreflightResult{Verdict: PreflightPass, Entries: entries, Verified: verified}
}

// truncateUTF8 cuts s to at most n bytes on a rune boundary, marking the cut.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// Encode renders the result as the termination message.
func (r PreflightResult) Encode() string {
	raw, err := json.Marshal(r)
	if err != nil { // a struct of strings, ints and a bool always marshals
		return `{"verdict":"fail","reason":"encode the preflight result"}`
	}
	return string(raw)
}

// ParsePreflightResult reads a termination message. Anything that is not a
// well-formed verdict is an error: the operator trusts only a pass it can read.
func ParsePreflightResult(msg string) (PreflightResult, error) {
	var r PreflightResult
	if err := json.Unmarshal([]byte(msg), &r); err != nil {
		return PreflightResult{}, fmt.Errorf("preflight result does not parse: %w", err)
	}
	switch {
	case r.Verdict == PreflightPass:
		return r, nil
	case r.Verdict == PreflightFail && r.Reason != "":
		return r, nil
	case r.Verdict == PreflightFail:
		return PreflightResult{}, errors.New("preflight result refuses without a reason")
	default:
		return PreflightResult{}, fmt.Errorf("preflight result has an unknown verdict %q", r.Verdict)
	}
}
