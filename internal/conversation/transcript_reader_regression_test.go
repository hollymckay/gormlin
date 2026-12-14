package conversation

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestColdLatestMetaDerivesLegacyOwnerFromResult(t *testing.T) {
	root := t.TempDir()
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	const id = "legacy-meta"
	path, transcript, err := files.path(id)
	if err != nil {
		t.Fatal(err)
	}
	line := transcriptFileLine{Version: transcriptFileVersion, EntryID: "legacy-result", Kind: "result",
		ConversationID: id, TranscriptID: transcript, OperationID: "op", At: time.Now().UTC(),
		Result: json.RawMessage(`{"standing_agent_id":"agent:legacy"}`)}
	raw, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	var meta ConversationMeta
	found, err := files.ReadFact(context.Background(), id, factMeta, &meta)
	if err != nil || !found || meta.RootID != id || meta.Title != "" {
		t.Fatalf("cold legacy meta = %+v found=%t err=%v; want root %q", meta, found, err, id)
	}
}

func TestTranscriptReadAtRequiresRequestedBytes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		n, want      int
		err, wantErr error
	}{
		{name: "complete", n: 4, want: 4},
		{name: "short without error", n: 3, want: 4, wantErr: io.ErrUnexpectedEOF},
		{name: "short EOF", n: 3, want: 4, err: io.EOF, wantErr: io.ErrUnexpectedEOF},
		{name: "other error", n: 3, want: 4, err: os.ErrPermission, wantErr: os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := transcriptReadAtError(tc.n, tc.want, tc.err); !errors.Is(got, tc.wantErr) || got == nil != (tc.wantErr == nil) {
				t.Fatalf("transcriptReadAtError = %v, want %v", got, tc.wantErr)
			}
		})
	}
}

func TestHistoricalWakeDropsBodiesAfterTheirUserLine(t *testing.T) {
	assistants := map[string][]transcriptFileLine{"op": {{EntryID: "assistant", Kind: "message"}}, "": {{EntryID: "copied", Kind: "message"}}}
	results := map[string]transcriptFileLine{"op": {EntryID: "result", Kind: "result"}, "": {EntryID: "copied-result", Kind: "result"}}
	dropPairedBodies("op", assistants, results)
	if len(assistants) != 1 || len(results) != 1 || assistants[""] == nil {
		t.Fatalf("past operation bodies retained: assistants=%d results=%d", len(assistants), len(results))
	}
	dropPairedBodies("", assistants, results)
	if len(assistants) != 0 || len(results) != 0 {
		t.Fatalf("copied-history bodies retained: assistants=%d results=%d", len(assistants), len(results))
	}
}

func TestHistoricalSnapshotReadsWhileTranscriptStateLockIsHeld(t *testing.T) {
	_, files := tailFixture(t, "wake-lock-free-snapshot", 1, 0, 0)
	id := "wake-lock-free-snapshot"
	_, transcript, err := files.path(id)
	if err != nil {
		t.Fatal(err)
	}
	unlock := files.lockConv(id, "test_hold_state")
	type outcome struct {
		stats transcriptScanStats
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		stats, err := files.scanTranscriptNewest(context.Background(), id, transcript, "lock_free_test", time.Time{}, func(transcriptFileLine, bool) bool { return false })
		done <- outcome{stats, err}
	}()
	select {
	case got := <-done:
		unlock()
		if got.err != nil || got.stats.stop != "visitor" {
			t.Fatalf("snapshot scan = %+v, err=%v", got.stats, got.err)
		}
	case <-time.After(500 * time.Millisecond):
		unlock()
		got := <-done
		t.Fatalf("snapshot waited on transcript state lock: stats=%+v err=%v", got.stats, got.err)
	}
}

func TestTranscriptScanIgnoresTornTailByDefault(t *testing.T) {
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "torn-tail"
	_, transcript, err := files.path(id)
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := files.path(id)
	if err != nil {
		t.Fatal(err)
	}
	valid := transcriptFileLine{Version: transcriptFileVersion, EntryID: "complete", Kind: factKinds,
		ConversationID: id, TranscriptID: transcript, Fact: "marker", Value: json.RawMessage(`{"ready":true}`)}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append(raw, '\n'), []byte(`{"version":`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	stats, err := files.scanTranscriptNewest(context.Background(), id, transcript, "torn_tail", time.Time{}, func(line transcriptFileLine, _ bool) bool {
		seen = append(seen, line.EntryID)
		return true
	})
	if err != nil || len(seen) != 1 || seen[0] != "complete" || stats.stop != "start" || !stats.tornTailIgnored {
		t.Fatalf("default scan = %v stats=%+v err=%v; want complete lines only", seen, stats, err)
	}
	if _, err := files.scanTranscriptNewest(context.Background(), id, transcript, "strict_torn_tail", time.Time{}, func(transcriptFileLine, bool) bool { return true }, true); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("strict scan error = %v, want incomplete tail", err)
	}
}

func TestGzipHistoricalWakeKeepsNewestDuplicateSource(t *testing.T) {
	const id, source = "gzip-duplicate-wake", "teams:sender:duplicate"
	b := &corpusBuilder{id: id}
	b.start()
	b.turn(1)
	b.turn(2)
	for i := range b.lines {
		line := &b.lines[i]
		if line.Kind == "message" && line.Role == "user" && line.Message != nil {
			line.Message.InboxItems[0].SourceRef = source
		}
	}
	plainRoot := t.TempDir()
	writeCorpusFile(t, plainRoot, id, b.lines)
	plainFiles, err := NewTranscriptFiles(plainRoot)
	if err != nil {
		t.Fatal(err)
	}
	plainPath, transcript, err := plainFiles.path(id)
	if err != nil {
		t.Fatal(err)
	}
	state, err := readTranscriptFile(plainPath, id, transcript, true)
	if err != nil {
		t.Fatal(err)
	}
	want := canonicalWakeAnswers(id, state)[source]
	if want == nil || want.WorkOriginID != "item-u-2" {
		t.Fatalf("canonical duplicate source answer = %+v", want)
	}

	gzipRoot := t.TempDir()
	gzipFiles, err := NewTranscriptFiles(gzipRoot)
	if err != nil {
		t.Fatal(err)
	}
	gzipPath, _, err := gzipFiles.path(id)
	if err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.Create(gzipPath + gzSuffix)
	if err != nil {
		t.Fatal(err)
	}
	zipper := gzip.NewWriter(output)
	if _, err = io.Copy(zipper, input); err != nil {
		t.Fatal(err)
	}
	if err = zipper.Close(); err != nil {
		t.Fatal(err)
	}
	if err = output.Close(); err != nil {
		t.Fatal(err)
	}
	if err = input.Close(); err != nil {
		t.Fatal(err)
	}
	got, stats, err := gzipFiles.historicalWakeStats(context.Background(), id, source, time.Time{})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("gzip wake = %+v stats=%+v err=%v; want newest %+v", got, stats, err, want)
	}
	if stats.direction != "forward_gzip" || stats.stop != "eof" || gzipFiles.openState(id) != nil {
		t.Fatalf("gzip scan stopped early or populated cache: %+v cache=%v", stats, gzipFiles.openState(id))
	}
}

func TestWakeLookupFindsHeadCommittedCopiedMessage(t *testing.T) {
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const id = "copied-wake"
	created := time.Now().UTC()
	item := seam.InboxItem{ItemID: "wake-item", SourceRef: "teams:copied:delivery"}
	messages := []Message{
		{MessageID: "user", ConversationID: id, Generation: 1, Role: "user", CreatedAt: created,
			Content: json.RawMessage(`{"text":"hello"}`), InboxItems: []seam.InboxItem{item}},
		{MessageID: "assistant", ConversationID: id, Generation: 1, Role: "assistant", CreatedAt: created.Add(time.Second),
			Content: json.RawMessage(`{"text":"answer"}`)},
	}
	if _, err := files.AppendCopiedMessages(context.Background(), id, messages); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(context.Background(), id, factHead, Head{ConversationID: id, HeadID: "head", Generation: 1,
		MessageID: "assistant", CommittedAt: created.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	wake, err := (&Store{transcriptFiles: files}).ReadTranscriptWake(context.Background(), seam.OpaqueID(id), item.SourceRef)
	if err != nil || wake == nil || wake.WorkOriginID != item.ItemID || wake.Result != nil {
		t.Fatalf("copied wake = %+v err=%v; want head-committed wake without a result", wake, err)
	}
}

func TestHistoricalWakeLogsWhenMarginStopsTheScan(t *testing.T) {
	_, files := tailFixture(t, "wake-margin", 1, 0, 0)
	id := "wake-margin"
	logs := captureLog(t)
	_, stats, err := files.historicalWakeStats(context.Background(), id, "absent-source", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if stats.stop != "visitor" {
		t.Fatalf("scan stop = %q, want visitor at the time margin", stats.stop)
	}
	records := logs.records("conversation transcript scan stopped at time bound")
	if len(records) != 1 || records[0]["source_ref"] != "absent-source" || records[0]["cause"] != "line_older_than_margin" {
		t.Fatalf("margin receipt = %v", records)
	}
}

func TestColdSetOnceFactsShareOneParsedState(t *testing.T) {
	const id = "cold-set-once"
	b := &corpusBuilder{id: id}
	b.start()
	root := t.TempDir()
	writeCorpusFile(t, root, id, b.lines)
	files, err := NewTranscriptFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	var owner ConversationRoot
	found, err := files.ReadFact(context.Background(), id, factRoot, &owner)
	if err != nil || !found {
		t.Fatalf("root read found=%t err=%v", found, err)
	}
	meta, found, err := readMetaFrom(context.Background(), files, id)
	if err != nil || !found {
		t.Fatalf("meta read found=%t err=%v", found, err)
	}
	if files.loads.Load() != 1 || files.openState(id) == nil || owner.StandingAgentID != "agent:corpus" || meta.RootID != id {
		t.Fatalf("root/meta reads loaded %d states, cache=%v owner=%+v meta=%+v", files.loads.Load(), files.openState(id), owner, meta)
	}
}

// A job result committed before a compaction lies below the context floor. The
// unbounded lookup stops at the floor and misses it; the lookup bounded by the
// time the result was recorded reads past the floor and finds it, so recovery
// does not deliver the result a second time (job 7d08b74c, 2026-12-14).
func TestTimeBoundedWakeLookupReadsPastTheContextFloor(t *testing.T) {
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const id = "floored-wake"
	recorded := time.Now().UTC()
	item := seam.InboxItem{ItemID: "wake-item", SourceRef: "job floored"}
	messages := []Message{
		{MessageID: "user", ConversationID: id, Generation: 1, Role: "user", CreatedAt: recorded,
			Content: json.RawMessage(`{"text":"result"}`), InboxItems: []seam.InboxItem{item}},
		{MessageID: "assistant", ConversationID: id, Generation: 1, Role: "assistant", CreatedAt: recorded.Add(time.Second),
			Content: json.RawMessage(`{"text":"answer"}`)},
	}
	if _, err := files.AppendCopiedMessages(ctx, id, messages); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, id, factHead, Head{ConversationID: id, HeadID: "head", Generation: 1,
		MessageID: "assistant", CommittedAt: recorded.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := files.appendContextFloor(ctx, id, 4, "checkpoint-1"); err != nil {
		t.Fatal(err)
	}
	store := &Store{transcriptFiles: files}
	if wake, err := store.ReadTranscriptWake(ctx, seam.OpaqueID(id), item.SourceRef); err != nil || wake != nil {
		t.Fatalf("unbounded lookup = %+v, %v; want nil: it stops at the context floor", wake, err)
	}
	wake, err := store.ReadTranscriptWakeSince(ctx, seam.OpaqueID(id), item.SourceRef, recorded)
	if err != nil || wake == nil || wake.WorkOriginID == "" {
		t.Fatalf("bounded lookup = %+v, %v; want the wake committed below the floor", wake, err)
	}
	after, err := store.ReadTranscriptWakeSince(ctx, seam.OpaqueID(id), item.SourceRef, time.Now().UTC().Add(time.Hour))
	if err != nil || after != nil {
		t.Fatalf("lookup bounded after the commit = %+v, %v; want nil", after, err)
	}
}
