package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/usagelog"
)

// shutdownWithHeldUsageLine refuses one usage line by blocking the month file
// until the last writer exits, leaving the durable staging queue writable.
func shutdownWithHeldUsageLine(t *testing.T) (saved int, log string) {
	t.Helper()
	root := t.TempDir()
	h, err := homes.Open(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	blocker := filepath.Join(root, usagelog.Path(at))
	if err := os.MkdirAll(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	line := usagelog.Line{Kind: usagelog.KindRequest, At: at, Request: &usagelog.Request{Conversation: "conversation", Finished: &at, Attempt: "attempt-exit", Operation: "operation-exit"}}
	if written, err := h.Usage.Append(line); err != nil || written {
		t.Fatalf("append = %v, %v; want a held line", written, err)
	}
	// Background work may still append while the homes close.
	h.Go("a last usage writer", func(stop <-chan struct{}) {
		<-stop
		late := line
		late.Request = &usagelog.Request{Conversation: "conversation", Finished: &at, Attempt: "attempt-late", Operation: "operation-late"}
		if _, err := h.Usage.Append(late); err != nil {
			t.Errorf("late append: %v", err)
		}
		if err := os.Remove(blocker); err != nil {
			t.Error(err)
		}
	})
	var logbuf bytes.Buffer
	stderr := diag.NewAsyncSink(slog.NewTextHandler(io.Discard, nil), 4)
	released := false
	code := shutdown(slog.New(slog.NewTextHandler(&logbuf, nil)), h, diag.NewFileSinkSlot(nil, "", ""), stderr, func() { released = true })
	if code != exitOK || !released || !mayReleaseProfile(h) {
		t.Fatalf("shutdown code = %d released = %v: %s", code, released, logbuf.String())
	}
	if err := h.Files.ReadJSONL(usagelog.Path(at), func([]byte) error { saved++; return nil }); err != nil {
		t.Fatal(err)
	}
	return saved, logbuf.String()
}

// gormlin_bugs:438: a line its month file refused was lost at an orderly exit.
func TestShutdownWritesHeldUsageLinesAfterTheLastWriter(t *testing.T) {
	saved, log := shutdownWithHeldUsageLine(t)
	if saved != 2 {
		t.Fatalf("saved lines = %d, want both held lines: %s", saved, log)
	}
}
