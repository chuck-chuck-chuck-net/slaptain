/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package backup

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The preflight Job's verdict (ADR-014 amendment 2026-12-14, decision 3): what
// Preflight returned, as the small structured termination message the
// operator reads.
func TestNewPreflightResult(t *testing.T) {
	partErr := fmt.Errorf("preflight: %w", &PartError{Part: PartName(2),
		Err: errors.New("backup set p/: part part-0002.ldif.gz has sha256 ab, the manifest records cd")})
	cases := []struct {
		name     string
		verified bool
		entries  int64
		err      error
		want     PreflightResult
	}{
		{"verified set", true, 42, nil, PreflightResult{Verdict: PreflightPass, Entries: 42, Verified: true}},
		{"single object", false, 0, nil, PreflightResult{Verdict: PreflightPass}},
		{"damaged part", true, 42, partErr, PreflightResult{Verdict: PreflightFail, Reason: partErr.Error(), Part: PartName(2)}},
		{"no manifest", false, 0, errors.New("backup set p/ has no manifest"),
			PreflightResult{Verdict: PreflightFail, Reason: "backup set p/ has no manifest"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NewPreflightResult(tc.verified, tc.entries, tc.err); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPreflightResultRoundTrip(t *testing.T) {
	for _, r := range []PreflightResult{
		{Verdict: PreflightPass, Entries: 7, Verified: true},
		{Verdict: PreflightPass},
		{Verdict: PreflightFail, Reason: "part part-0002.ldif.gz is missing", Part: PartName(2)},
	} {
		got, err := ParsePreflightResult(r.Encode())
		if err != nil || got != r {
			t.Errorf("round trip of %+v: got %+v, %v", r, got, err)
		}
	}
}

// The kubelet keeps at most 4096 bytes of a termination message; a long
// reason must not push the verdict out of it.
func TestPreflightResultStaysSmall(t *testing.T) {
	r := NewPreflightResult(true, 1, errors.New(strings.Repeat("é", 10000)))
	msg := r.Encode()
	if len(msg) > 2048 {
		t.Fatalf("encoded result is %d bytes", len(msg))
	}
	got, err := ParsePreflightResult(msg)
	if err != nil || got.Verdict != PreflightFail || !strings.HasPrefix(got.Reason, "é") {
		t.Fatalf("truncated result does not read back as a refusal: %+v, %v", got, err)
	}
	// JSON escapes a control byte into six.
	if msg := NewPreflightResult(false, 0, errors.New(strings.Repeat("\x01", 10000))).Encode(); len(msg) > 4096 {
		t.Fatalf("escaped result is %d bytes, over the termination message's 4096", len(msg))
	}
}

// Only a well-formed verdict counts: an empty, truncated or foreign message,
// or one with an unknown verdict, is not a pass.
func TestParsePreflightResultRefusesWhatItCannotRead(t *testing.T) {
	for _, msg := range []string{
		"",
		"Error: something broke",
		`{"verdict":"pass"`,
		`{"verdict":"maybe"}`,
		`{"reason":"x"}`,
		`{"verdict":"fail"}`,
	} {
		if r, err := ParsePreflightResult(msg); err == nil {
			t.Errorf("ParsePreflightResult(%q) = %+v, want an error", msg, r)
		}
	}
}
