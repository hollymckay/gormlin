package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func historyFixtureTerminalFrames(t *testing.T, files *TranscriptFiles, id seam.OpaqueID) ([]seam.ConversationFrame, error) {
	t.Helper()
	snapshot, err := files.captureHistory(context.Background(), seam.ConversationAttachment{ConversationID: id}, historyCursor{}, nil, false)
	if err != nil {
		return nil, err
	}
	page, err := (&Store{log: slog.Default()}).historyPage(id, snapshot)
	var frames []seam.ConversationFrame
	for _, item := range page.Items {
		frames = append(frames, item.TerminalFrames...)
	}
	return frames, err
}

func TestConversationHistoryBoundsGroupsAndPinsOlderPages(t *testing.T) {
	ctx := context.Background()
	files, err := NewTranscriptFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const id = "page-history"
	const firstOp = "first-pair"
	const latestOp = "latest-pair"
	attachment := seam.ConversationAttachment{ConversationID: id, AttachmentID: "first-attachment"}
	if err := files.AppendFact(ctx, id, factRoot, ConversationRoot{StandingAgentID: "agent"}); err != nil {
		t.Fatal(err)
	}
	if err := files.AppendFact(ctx, id, factHead, makeHead(id, "root", 0, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	addPair := func(operation string, generation int, outcome seam.Outcome) TranscriptFileRef {
		t.Helper()
		for _, role := range []string{"user", "assistant"} {
			message := Message{MessageID: operation + "-" + role, ConversationID: id, Content: json.RawMessage(`{"blocks":[{"type":"text","text":"saved"}]}`)}
			if role == "assistant" {
				message.Outcome = outcome
			}
			if _, _, err := files.AppendMessage(ctx, message, int64(generation), role, operation); err != nil {
				t.Fatal(err)
			}
		}
		result, err := json.Marshal(seam.Result{Envelope: seam.Envelope{OperationID: seam.OpaqueID(operation)}, ConversationID: id,
			MessageID: seam.OpaqueID(operation + "-user"), ConversationHeadID: seam.OpaqueID(operation + "-head"), ConversationGeneration: generation,
			Outcome: outcome, PartialCommitted: outcome != seam.OutcomeCompleted,
			Error: &seam.TypedError{Code: seam.CodeRouteUnavailable, Message: "saved cause"}})
		if err != nil {
			t.Fatal(err)
		}
		ref, err := files.AppendResult(ctx, id, operation, int64(generation), result, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	addFailure := func(operation string) TranscriptFileRef {
		t.Helper()
		if _, err := files.AppendAdmission(ctx, id, operation, 1, json.RawMessage(`{"state":"accepted"}`), seam.AcceptedOrigin{Kind: "local-gui"}); err != nil {
			t.Fatal(err)
		}
		ref, err := files.AppendResult(ctx, id, operation, 1, json.RawMessage(`{"outcome":"failed"}`), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}

	first := addPair(firstOp, 1, seam.OutcomeCompleted)
	failures := make([]TranscriptFileRef, 21)
	for i := range failures {
		failures[i] = addFailure(fmt.Sprintf("failed-%d", i))
	}
	latest := addPair(latestOp, 2, seam.OutcomeInterrupted)
	frame := func(op string, seq int64) seam.ConversationFrame {
		return seam.ConversationFrame{OperationID: seam.OpaqueID(op),
			FrameCoordinate: seam.FrameCoordinate{ConversationID: id, ConversationSequence: seq}}
	}

	snapshot, err := files.captureHistory(ctx, attachment, historyCursor{}, []seam.ConversationFrame{
		frame(firstOp, 1), frame("failed-0", 2), frame("live", 3),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.pending) != 1 || snapshot.pending[0].ConversationSequence != 3 {
		t.Fatalf("pending = %+v, want only live sequence 3", snapshot.pending)
	}
	store := &Store{log: slog.Default()}
	newest, err := store.historyPage(id, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(newest.Items) != 20 || newest.Items[0].EntryID != failures[2].EntryID || newest.Items[19].EntryID != latest.EntryID {
		t.Fatalf("newest page order has %d items, expected failure 2 through latest pair", len(newest.Items))
	}
	if entry := newest.Items[19].Entries; len(entry) != 1 || entry[0].Response == nil {
		t.Fatalf("published pair split: %+v", entry)
	}

	checkPartialHistory(t, newest.Items[19].TerminalFrames)

	livePartial := frame(latestOp, 4)
	livePartial.EventKey = "result"
	legacy, err := files.captureHistory(ctx, attachment, historyCursor{}, []seam.ConversationFrame{livePartial}, true)
	if err != nil {
		t.Fatal(err)
	}
	legacyPage, err := store.historyPage(id, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacyPage.Items) != 23 || legacyPage.OlderCursor != "" {
		t.Fatalf("legacy projection has %d items and cursor %q, want all 23 groups", len(legacyPage.Items), legacyPage.OlderCursor)
	}
	old := seam.ConversationHydration{PendingFrames: legacy.pending}
	applyLegacyHistory(&old, legacyPage)
	if len(old.Transcript.Entries) != 2 || len(old.PendingFrames) != 43 || old.History != nil {
		t.Fatalf("legacy reply has %d entries and %d frames, expected 2 pairs and 43 frames", len(old.Transcript.Entries), len(old.PendingFrames))
	}
	if frame := old.PendingFrames[42]; frame.OperationID != latestOp || frame.ConversationSequence != 4 {
		t.Fatalf("legacy replaced live partial result with historical evidence: %+v", frame)
	}
	old = seam.ConversationHydration{}
	applyLegacyHistory(&old, legacyPage)
	checkPartialHistory(t, old.PendingFrames[len(old.PendingFrames)-1:])

	addPair("appended-after-snapshot", 3, seam.OutcomeCompleted)
	cursor, err := decodeHistoryCursor(newest.OlderCursor)
	if err != nil {
		t.Fatal(err)
	}
	olderSnapshot, err := files.captureHistory(ctx, attachment, cursor, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	older, err := store.historyPage(id, olderSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Items) != 3 || older.Items[0].EntryID != first.EntryID || older.Items[2].EntryID != failures[1].EntryID || older.OlderCursor != "" {
		t.Fatalf("older page has %d items, expected first pair and two failures without another cursor", len(older.Items))
	}
	if frames := older.Items[1].TerminalFrames; len(frames) != 2 || frames[0].EventKey != "accepted" || frames[1].EventKey != "result" || frames[1].ConversationSequence != 0 {
		t.Fatalf("saved failure did not keep its admission and historical result together: %+v", frames)
	}

}

func checkPartialHistory(t *testing.T, frames []seam.ConversationFrame) {
	t.Helper()
	if len(frames) != 1 || frames[0].ConversationSequence != 0 {
		t.Fatalf("partial result should add one undelivered terminal frame, got %+v", frames)
	}
	var result seam.Result
	if err := json.Unmarshal(frames[0].Payload, &result); err != nil || !result.PartialCommitted || result.Error == nil || result.Error.Message != "saved cause" {
		t.Fatalf("partial result lost its saved cause: %+v, %v", result, err)
	}
}
