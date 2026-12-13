package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// failTranscriptSync makes the Sync after an append fail while on is true. The
// hooks are set once and only the flag changes, so the background retry that
// runs afterwards never races the test.
func failTranscriptSync(t *testing.T) *atomic.Bool {
	t.Helper()
	on := &atomic.Bool{}
	oldSync, oldBackoff := transcriptFileSync, transcriptSyncBackoff
	transcriptFileSync = func(file *os.File) error {
		if on.Load() {
			return errors.New("injected sync failure")
		}
		return oldSync(file)
	}
	transcriptSyncBackoff = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	t.Cleanup(func() { transcriptFileSync, transcriptSyncBackoff = oldSync, oldBackoff })
	return on
}

func waitSyncRetryDone(t *testing.T, files *TranscriptFiles, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		files.mapMu.Lock()
		running := files.syncing[id]
		files.mapMu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the background sync retry did not finish")
}

// A Sync that fails after the write succeeded leaves the line in the file and in
// the state. The next append and read use that state: no reparse, no refusal.
func TestAppendSyncFailureKeepsLineAndNeverReparses(t *testing.T) {
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, "conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	unlock := files.lockConv("conv", "test")
	_, _, _, _ = files.state("conv")
	unlock()
	before := files.openState("conv")
	loads := files.loads.Load()
	failing := failTranscriptSync(t)
	failing.Store(true)
	if err := files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "1"}); err != nil {
		t.Fatalf("append whose Sync failed = %v; the line was written", err)
	}
	if err := files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "2"}); err != nil {
		t.Fatalf("next append = %v", err)
	}
	failing.Store(false)
	waitSyncRetryDone(t, files, "conv")
	lines, _, err := files.factLines(ctx, "conv", FactPlan, 10)
	if err != nil || len(lines) != 2 {
		t.Fatalf("plan lines = %d, %v; want both appends", len(lines), err)
	}
	if files.openState("conv") != before || files.loads.Load() != loads {
		t.Fatal("the transcript was parsed again after a failed Sync")
	}
	path, _, _ := files.path("conv")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := countLines(raw); n != 3 {
		t.Fatalf("file holds %d lines, want 3 (root + two plan facts)", n)
	}
}

// A write that failed leaves nothing in the file and nothing in the state; the
// next append writes the line normally.
func TestAppendWriteFailureLeavesFileUnchanged(t *testing.T) {
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, "conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	path, _, _ := files.path("conv")
	sizeBefore := fileSize(t, path)
	oldWrite := transcriptFileWrite
	var failing atomic.Bool
	failing.Store(true)
	transcriptFileWrite = func(file *os.File, body []byte) (int, error) {
		if failing.Load() {
			n, _ := file.Write(body[:len(body)/2]) // a partial write, then the error
			return n, errors.New("injected write failure")
		}
		return oldWrite(file, body)
	}
	t.Cleanup(func() { transcriptFileWrite = oldWrite })
	err = files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "1"})
	var attempted *TranscriptAppendError
	if !errors.As(err, &attempted) || attempted.MayHaveWritten {
		t.Fatalf("failed write = %v; want a TranscriptAppendError that says nothing was written", err)
	}
	if got := fileSize(t, path); got != sizeBefore {
		t.Fatalf("file is %d bytes after a failed write, was %d", got, sizeBefore)
	}
	failing.Store(false)
	if err := files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "1"}); err != nil {
		t.Fatalf("next append = %v", err)
	}
	lines, _, err := files.factLines(ctx, "conv", FactPlan, 10)
	if err != nil || len(lines) != 1 {
		t.Fatalf("plan lines = %d, %v; want exactly one", len(lines), err)
	}
}

// Archive and the plan-resume confirmation no longer wait for an fsync or a
// parse, and no longer refuse, after a Sync failed.
func TestArchiveAndConfirmAfterSyncFailure(t *testing.T) {
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, "conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	failing := failTranscriptSync(t)
	failing.Store(true)
	if err := files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmOperatorFacts(ctx, "conv"); err != nil {
		t.Fatalf("ConfirmOperatorFacts = %v", err)
	}
	if err := files.moveToArchive("conv"); err != nil {
		t.Fatalf("archive after a failed Sync = %v", err)
	}
	failing.Store(false)
	waitSyncRetryDone(t, files, "conv")
	if _, err := statTranscript(mustArchivePath(t, files, "conv")); err != nil {
		t.Fatalf("archived file missing: %v", err)
	}
}

// Archiving can remove the active path while a retry holds its writable handle.
// The retry syncs that moved file and never recreates the old path.
func TestArchiveWhileSyncRetryHandleOpen(t *testing.T) {
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, "conv", factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	active, _, err := files.path("conv")
	if err != nil {
		t.Fatal(err)
	}
	oldSync, oldBackoff := transcriptFileSync, transcriptSyncBackoff
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	transcriptSyncBackoff = []time.Duration{5 * time.Millisecond}
	transcriptFileSync = func(file *os.File) error {
		switch calls.Add(1) {
		case 1:
			return errors.New("injected sync failure")
		case 2:
			close(entered)
			<-release
		}
		return oldSync(file)
	}
	t.Cleanup(func() { transcriptFileSync, transcriptSyncBackoff = oldSync, oldBackoff })
	if err := files.AppendFact(ctx, "conv", FactPlan, map[string]string{"n": "1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("sync retry did not reach the held file handle")
	}
	archiveErr := files.moveToArchive("conv")
	close(release)
	if archiveErr != nil {
		t.Fatalf("archive while sync retry held its file = %v", archiveErr)
	}
	waitSyncRetryDone(t, files, "conv")
	if _, err := os.Stat(active); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry recreated the active transcript: stat error = %v", err)
	}
	if _, err := statTranscript(mustArchivePath(t, files, "conv")); err != nil {
		t.Fatalf("archived file missing after retry: %v", err)
	}
}

// Building work history after a failed Sync reads what is there: the pin, the
// admission read and the command scan all succeed.
func TestWorkReplayBuildsHistoryAfterSyncFailure(t *testing.T) {
	ctx := context.Background()
	s, files, cmd, accepted, origin := workReplayFixture(t)
	raw, _ := json.Marshal(accepted)
	failing := failTranscriptSync(t)
	failing.Store(true)
	if _, err := files.AppendWorkAdmission(ctx, "conv", "operation", 1, raw, origin, cmd); err != nil {
		t.Fatalf("admission append whose Sync failed = %v", err)
	}
	if _, err := pinWorkReplayHome(files); err != nil {
		t.Fatalf("pin after a failed Sync = %v", err)
	}
	got, err := s.readRetainedWorkAdmission(ctx, "conv", "origin", "cmd", 1)
	if err != nil || !got.Found {
		t.Fatalf("admission read = %+v, %v", got, err)
	}
	pinned, _ := withWorkReplayPin(ctx, files)
	found, err := s.scanRetainedWorkCommand(pinned, "cmd")
	if err != nil || !found.Found {
		t.Fatalf("command scan = %+v, %v", found, err)
	}
	failing.Store(false)
	waitSyncRetryDone(t, files, "conv")
}

// The scan skips a transcript whose bytes do not contain the command id, and
// never skips one that could hold it escaped.
func TestTranscriptMentions(t *testing.T) {
	path := t.TempDir() + "/t.jsonl"
	pad := make([]byte, 3<<20)
	for i := range pad {
		pad[i] = 'x'
	}
	body := append(append(append([]byte{}, pad...), []byte(`"command_id":"cmd-42"`)...), pad...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if !transcriptMentions(path, "cmd-42") {
		t.Fatal("a command id deep inside the file was not found")
	}
	if transcriptMentions(path, "cmd-43") {
		t.Fatal("an absent command id was reported present")
	}
	if !transcriptMentions(path, "cmd<43") {
		t.Fatal("an id that JSON would escape must never be skipped")
	}
	if !transcriptMentions(path+".missing", "cmd-43") {
		t.Fatal("an unreadable file must be left to the full read")
	}
	split := t.TempDir() + "/s.jsonl"
	edge := append(make([]byte, 1<<20-3), []byte("cmd-42")...) // straddles the first read boundary
	if err := os.WriteFile(split, edge, 0o600); err != nil {
		t.Fatal(err)
	}
	if !transcriptMentions(split, "cmd-42") {
		t.Fatal("a command id across a read boundary was not found")
	}
}

func countLines(raw []byte) int {
	n := 0
	for _, b := range raw {
		if b == '\n' {
			n++
		}
	}
	return n
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
