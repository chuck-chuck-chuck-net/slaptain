/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package backup

import "testing"

// A finished backup's size reaches status from the Job, not from the store.
func TestNewUploadResult(t *testing.T) {
	m := validManifest()
	m.Parts = []Part{{Name: PartName(1), Size: 1000}, {Name: PartName(2), Size: 24}}
	m.EntryCount = 7
	got := NewUploadResult("p/c/d/T/manifest.json", &m)
	want := UploadResult{ManifestKey: "p/c/d/T/manifest.json", SizeBytes: 1024, Parts: 2, Entries: 7}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	back, err := ParseUploadResult(got.Encode())
	if err != nil || back != want {
		t.Fatalf("round trip: %+v, %v", back, err)
	}
}

func TestParseUploadResultRefusesWhatItCannotRead(t *testing.T) {
	for _, msg := range []string{
		"",
		"Error: upload failed",
		`{"manifestKey":"k"`,
		`{"sizeBytes":5,"parts":1}`,
		`{"manifestKey":"k","sizeBytes":5,"parts":0}`,
	} {
		if r, err := ParseUploadResult(msg); err == nil {
			t.Errorf("ParseUploadResult(%q) = %+v, want an error", msg, r)
		}
	}
}
