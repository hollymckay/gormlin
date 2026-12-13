package conversation

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A settled operation must not hold its stream frames: every frame of every
// turn used to stay in RAM until the conversation was archived. This drives the
// real store path, settles 200 operations of 100 one-kilobyte deltas each, and
// checks what the frame book keeps.
func TestSettledOperationReleasesStreamFrames(t *testing.T) {
	conv := seam.OpaqueID("frames-" + string(seam.NewOpaqueID()))
	liveOp := seam.NewOpaqueID()
	toolCallID := seam.OpaqueID("call-" + string(seam.NewOpaqueID()))
	var ops []seam.OpaqueID
	t.Cleanup(func() {
		journal.mu.Lock()
		for _, op := range ops {
			delete(journal.intents, string(op))
		}
		journal.mu.Unlock()
		frameStore.mu.Lock()
		for _, f := range frameStore.byID[string(conv)] {
			delete(frameStore.byKey, workFrameKey{f.OperationID, f.EventKey})
		}
		delete(frameStore.byID, string(conv))
		frameStore.mu.Unlock()
	})

	lastSeq, seen := int64(0), map[int64]bool{}
	store := func(frame seam.ConversationFrame) seam.ConversationFrame {
		frame.ConversationID = conv
		out, err := storeJournalFrame(frame)
		if err != nil {
			t.Fatalf("store %s/%s: %v", frame.OperationID, frame.EventKey, err)
		}
		if out.ConversationSequence <= lastSeq || seen[out.ConversationSequence] {
			t.Fatalf("sequence %d after %d for %s/%s: sequences must strictly increase and never repeat",
				out.ConversationSequence, lastSeq, frame.OperationID, frame.EventKey)
		}
		lastSeq, seen[out.ConversationSequence] = out.ConversationSequence, true
		return out
	}
	textPayload := func(op seam.OpaqueID, seq int64) []byte {
		raw, err := json.Marshal(seam.StreamEvent{
			Envelope:  seam.Envelope{SchemaVersion: seam.SchemaStreamEvent, OperationID: op},
			StreamID:  seam.NewOpaqueID(),
			Sequence:  seq,
			EventType: "content.delta",
			Delta:     &seam.Content{Blocks: []seam.ContentBlock{{Type: seam.ContentBlockText, Text: strings.Repeat("x", 1024)}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	admit := func(op seam.OpaqueID) {
		accepted := seam.Accepted{Envelope: seam.Envelope{SchemaVersion: seam.SchemaAccepted, OperationID: op}, ConversationID: conv, State: seam.AcceptanceAccepted}
		if err := admitDispatchIntent(dispatchIntent{OperationID: string(op), ConversationID: string(conv), Accepted: accepted}); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
		store(seam.ConversationFrame{OperationID: op, EventKey: "accepted", SchemaVersion: seam.SchemaAccepted})
	}

	// One operation is still live: it must keep every stream frame it wrote.
	admit(liveOp)
	store(seam.ConversationFrame{OperationID: liveOp, EventKey: "stream:0", SchemaVersion: seam.SchemaStreamEvent, Payload: textPayload(liveOp, 0)})
	toolRaw, err := json.Marshal(seam.StreamEvent{
		Envelope:  seam.Envelope{SchemaVersion: seam.SchemaStreamEvent, OperationID: liveOp},
		EventType: seam.StreamToolStarted,
		Delta: &seam.Content{Blocks: []seam.ContentBlock{{
			Type:     seam.ContentBlockToolUse,
			ToolCall: &seam.ToolCall{ID: toolCallID, Name: "fs.read", Arguments: json.RawMessage(`{"path":"x"}`)},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store(seam.ConversationFrame{OperationID: liveOp, EventKey: "stream:1", SchemaVersion: seam.SchemaStreamEvent, Payload: toolRaw})
	store(seam.ConversationFrame{OperationID: liveOp, EventKey: "stream:2", SchemaVersion: seam.SchemaStreamEvent, Payload: textPayload(liveOp, 2)})
	if got := len(journalFramesAfter(string(conv), 0)); got != 4 {
		t.Fatalf("a live operation holds %d frames, want 4", got)
	}

	// A transcript read that starts before any release must keep reading the
	// frames it captured, unchanged, even after the slice is rebuilt.
	snapshot, through := snapshotJournalFrames(string(conv))
	if len(snapshot) != 4 || through != lastSeq {
		t.Fatalf("snapshot: %d frames through %d, want 4 through %d", len(snapshot), through, lastSeq)
	}
	snapshotCopy := append([]seam.ConversationFrame(nil), snapshot...)

	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	countBefore := frameCount()

	for i := 0; i < 200; i++ {
		op := seam.NewOpaqueID()
		admit(op)
		for n := 0; n < 100; n++ {
			store(seam.ConversationFrame{OperationID: op, EventKey: fmt.Sprintf("stream:%d", n), SchemaVersion: seam.SchemaStreamEvent, Payload: textPayload(op, int64(n))})
		}
		store(seam.ConversationFrame{OperationID: op, EventKey: "result", SchemaVersion: seam.SchemaResult, Payload: []byte(`{"outcome":"completed"}`)})
	}

	var after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&after)
	countAfter := frameCount()
	t.Logf("HeapAlloc before=%d after=%d delta=%d; frames before=%d after=%d, stream frames written=%d",
		before.HeapAlloc, after.HeapAlloc, int64(after.HeapAlloc)-int64(before.HeapAlloc), countBefore, countAfter, 200*100)

	// (a) Only the accepted and result frames of the settled operations remain.
	wantDelta := int64(200 * 2)
	if got := countAfter - countBefore; got != wantDelta {
		t.Fatalf("%d frames kept per 200 settled operations, want %d (stream frames retained)", got, wantDelta)
	}
	if got := len(journalFramesAfter(string(conv), 0)); got != 4+int(wantDelta) {
		t.Fatalf("conversation keeps %d frames, want %d", got, 4+int(wantDelta))
	}
	for _, op := range ops[1:] {
		if frames := operationFrames(op, seam.SchemaStreamEvent); len(frames) != 0 {
			t.Fatalf("settled operation %s still holds %d stream frames", op, len(frames))
		}
		if _, ok := journalFrameFor(op, "stream:0"); ok {
			t.Fatalf("settled operation %s still answers for stream:0", op)
		}
		if _, ok := journalFrameFor(op, "result"); !ok {
			t.Fatalf("settled operation %s lost its result frame", op)
		}
	}

	// (b) The operation without a result keeps every stream frame, and the tool
	// authorization readers still answer for it.
	if frames := operationFrames(liveOp, seam.SchemaStreamEvent); len(frames) != 3 {
		t.Fatalf("live operation holds %d stream frames, want 3", len(frames))
	}
	if !(&Store{}).OperationToolStarted(liveOp, string(toolCallID)) {
		t.Fatal("OperationToolStarted no longer answers for a live operation's tool.started frame")
	}

	// (c) The next frame still takes the sequence after the released turn's result.
	prior := lastSeq
	next := store(seam.ConversationFrame{OperationID: liveOp, EventKey: "stream:3", SchemaVersion: seam.SchemaStreamEvent, Payload: textPayload(liveOp, 3)})
	if next.ConversationSequence != prior+1 {
		t.Fatalf("next frame took sequence %d, want %d", next.ConversationSequence, prior+1)
	}

	// (d) The snapshot captured before a release reads the same frames after it.
	if len(snapshot) != len(snapshotCopy) {
		t.Fatalf("snapshot length changed from %d to %d", len(snapshotCopy), len(snapshot))
	}
	for i := range snapshotCopy {
		if !reflect.DeepEqual(snapshot[i], snapshotCopy[i]) {
			t.Fatalf("snapshot frame %d changed after release", i)
		}
	}
}
