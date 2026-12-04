package cmd

import (
	"os"
	"slices"
	"testing"
)

// kubectl refuses a TTY together with stderr when nothing is a terminal
// ("tty and stderr cannot both be true"), and slctl then fell back to streaming
// the container's logs: a scripted `slctl debug -- <cmd>` lost its attach and
// raced the container's exit. A TTY is requested only for a terminal.
func TestDebugAttachFlags(t *testing.T) {
	if got := debugAttachFlags(true); !slices.Equal(got, []string{"-i", "-t"}) {
		t.Errorf("terminal: %v, want [-i -t]", got)
	}
	// Without a terminal there is nothing to attach: kubectl ends an attach
	// at stdin's EOF and leaves the container running unread, so slctl runs it
	// detached and follows its logs instead.
	if got := debugAttachFlags(false); len(got) != 0 {
		t.Errorf("no terminal: %v, want no attach flags", got)
	}
}

// /dev/null is a character device and not a terminal; a script that runs
// `slctl debug ... </dev/null` must not be given a TTY.
func TestDevNullIsNotATerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if isTerminal(f) {
		t.Errorf("%s reads as a terminal", os.DevNull)
	}
}
