package main

import (
	"context"
	"testing"
)

// Captured 2026-11-03 09:14:39: a titlebar close retired the shell channel, which cancels
// the run context, and the run receipt said "interrupt".
func TestWindowWaitNamesShellRetirement(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(shellRetired("window_closing"))
	if got := waitForWindowExit(ctx, nil, -1, nil); got != "window_closing" {
		t.Fatalf("shell retirement returned %q", got)
	}
}
