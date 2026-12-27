package main

import (
	"bytes"
	"log/slog"
	"os"
	"testing"
)

// Class 6: send-input refuses locally without starting the host or logging the ticket.
func TestSendInput(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", state)
	var logs bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	if ok, code := sendInput([]string{"send-input", "!"}); !ok || code != 1 {
		t.Fatal("bad ticket not handled")
	}
	if ok, _ := sendInput([]string{"other", "send-input"}); ok {
		t.Fatal("unrelated invocation handled")
	}
	for _, root := range []string{home, state} {
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatal("command touched host state")
		}
	}
	if logs.Len() != 0 {
		t.Fatal("command logged its refusal")
	}
}
