/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Every subcommand shares one flag set, which is built before the subcommand
// is chosen: a flag defined twice panics in every Job step, copy-binary
// included. Running the cheapest step proves the set builds.
func TestS3SubcommandFlagSetBuilds(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "manager")
	saved := os.Args
	t.Cleanup(func() { os.Args = saved })
	os.Args = []string{"manager", "copy-binary", "--to", dst}
	if !maybeRunS3Subcommand() {
		t.Fatal("copy-binary was not recognised as a subcommand")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("copy-binary wrote nothing: %v", err)
	}
}
