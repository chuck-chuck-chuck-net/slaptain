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
)

// The backup Job reports what it uploaded through its upload container's
// termination message (ADR-014 amendment 2026-12-14, decision 3: the operator
// reads nothing from the store, not even a finished backup's manifest).

// UploadResult is what a backup Job uploaded.
type UploadResult struct {
	ManifestKey string `json:"manifestKey"`
	// SizeBytes is the sum of the parts.
	SizeBytes int64 `json:"sizeBytes"`
	Parts     int   `json:"parts"`
	Entries   int64 `json:"entries"`
}

// NewUploadResult describes the set m uploaded under manifestKey.
func NewUploadResult(manifestKey string, m *Manifest) UploadResult {
	r := UploadResult{ManifestKey: manifestKey, Parts: len(m.Parts), Entries: m.EntryCount}
	for _, p := range m.Parts {
		r.SizeBytes += p.Size
	}
	return r
}

// Encode renders the result as the termination message.
func (r UploadResult) Encode() string {
	raw, _ := json.Marshal(r) // strings and integers always marshal
	return string(raw)
}

// ParseUploadResult reads a backup Job's termination message. Anything that is
// not a result naming a manifest and at least one part is an error.
func ParseUploadResult(msg string) (UploadResult, error) {
	var r UploadResult
	if err := json.Unmarshal([]byte(msg), &r); err != nil {
		return UploadResult{}, fmt.Errorf("upload result does not parse: %w", err)
	}
	if r.ManifestKey == "" || r.Parts < 1 {
		return UploadResult{}, errors.New("upload result names no manifest or no part")
	}
	return r, nil
}
