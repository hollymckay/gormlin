package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// ---- the parse receipt ----

type recordBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *recordBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *recordBuffer) records(msg string) []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(b.buf.String(), "\n") {
		var rec map[string]any
		if line != "" && json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

func captureLog(t *testing.T) *recordBuffer {
	t.Helper()
	buf := &recordBuffer{}
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	return buf
}

func TestParseReasonGroupsCallers(t *testing.T) {
	for site, want := range map[string]string{"coordinate": "coordinate", "hydrate": "open_ui", "committed_snapshot": "snapshot_read", "child_run_read": "child_result", "terminal_results": "recovery", "read_ref": "result_ref",
		"wake_by_source": "inbox_wake", "goal_child_invocation": "boot_pass:goal_child_invocation",
		"append": "commit", "append_copied": "commit", "has_line": "boot_pass:has_line", "work_replay_pin": "boot_pass:work_replay_pin",
		"goal_strict_coverage": "boot_pass:goal_strict_coverage", "read_fact": "other", "": "other"} {
		if got := parseReason(site); got != want {
			t.Errorf("parseReason(%q) = %q, want %q", site, got, want)
		}
	}
}

// ---- hydrate ----

func TestHydrateReadsTheCommittedTranscriptWithoutContinuationOrCopies(t *testing.T) {
	root := t.TempDir()
	b := &corpusBuilder{id: "hydrate-view"}
	b.start()
	b.turn(1)
	b.turn(2)
	writeCorpusFile(t, root, b.id, b.lines)
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	view, err := loadTranscriptView(ctx, b.id, files)
	if err != nil {
		t.Fatal(err)
	}
	if view.Continuation != nil || len(view.Messages) != 4 || view.Generation != 2 || view.StandingAgentID != "agent:corpus" {
		t.Fatalf("view: continuation=%v messages=%d generation=%d owner=%q", view.Continuation, len(view.Messages), view.Generation, view.StandingAgentID)
	}
	// The view shares the parsed transcript's bytes; a snapshot is a copy.
	_, copies, err := files.committedSnapshot(ctx, b.id)
	if err != nil {
		t.Fatal(err)
	}
	if &view.Messages[0].Content[0] == &copies[0].Content[0] {
		t.Fatal("committedSnapshot returned the parsed transcript's own bytes")
	}
	again, _, err := files.committedView(ctx, b.id)
	if err != nil || again.HeadID != view.HeadID {
		t.Fatalf("view read twice: %v %+v", err, again)
	}
}

// checkColdCoordinate reads id's coordinate from a cold view over dir twice.
// The first read may parse (no summary has been saved for a transcript copied
// in by hand) and must save one; the second must read the summary and parse
// nothing. It returns the milliseconds each took.
