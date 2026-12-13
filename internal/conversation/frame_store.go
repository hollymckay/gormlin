package conversation

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools/actionlog"
)

// frameBook is the one in-process store of conversation frames: the dispatch
// stream, terminal results, work and child frames alike. Each conversation has
// one sequence; each (operation, event key) names at most one frame. Frames end
// at exit; what outlives them is the transcript file.
type frameBook struct {
	mu    sync.Mutex
	byID  map[string][]seam.ConversationFrame // by conversation, in sequence order
	byKey map[workFrameKey]seam.ConversationFrame
}

var frameStore = &frameBook{byID: map[string][]seam.ConversationFrame{}, byKey: map[workFrameKey]seam.ConversationFrame{}}

// storeJournalFrame assigns the next conversation sequence to a frame and keeps
// it. One frame per (operation, event key): a second one returns the stored
// frame with a frame_duplicate error.
func storeJournalFrame(frame seam.ConversationFrame) (seam.ConversationFrame, error) {
	return storeJournalFrameContext(context.Background(), frame)
}

func storeJournalFrameContext(ctx context.Context, frame seam.ConversationFrame) (seam.ConversationFrame, error) {
	frameStore.mu.Lock()
	key := workFrameKey{frame.OperationID, frame.EventKey}
	if existing, dup := frameStore.byKey[key]; dup {
		frameStore.mu.Unlock()
		return existing, journalError(seam.CodeProtocolUnqualified, "frame_duplicate", "The operation already has a frame with this event key.")
	}
	conv := string(frame.ConversationID)
	var next int64 = 1
	if list := frameStore.byID[conv]; len(list) > 0 {
		next = list[len(list)-1].ConversationSequence + 1
	}
	frame.ConversationSequence = next
	if frame.FrameID == "" {
		frame.FrameID = seam.NewOpaqueID()
	}
	if frame.CreatedAt.IsZero() {
		frame.CreatedAt = time.Now().UTC()
	}
	frameStore.byID[conv] = append(frameStore.byID[conv], frame)
	frameStore.byKey[key] = frame
	released, releasedBytes, kept, heldTotal := 0, 0, 0, 0
	if frame.SchemaVersion == seam.SchemaResult {
		released, releasedBytes = releaseStreamFramesLocked(conv, frame.OperationID)
		kept, heldTotal = len(frameStore.byID[conv]), len(frameStore.byKey)
	}
	frameStore.mu.Unlock()
	slog.Debug("frame stored", "module", "conversation", "operation_id", frame.OperationID, "event_key", frame.EventKey,
		"conversation_id", frame.ConversationID, "sequence", frame.ConversationSequence, "schema", frame.SchemaVersion)
	if released > 0 {
		slog.Debug("frames released", "module", "conversation", "operation_id", frame.OperationID,
			"conversation_id", frame.ConversationID, "released", released, "released_bytes", releasedBytes,
			"kept", kept, "held_total", heldTotal)
	}
	recordActionFrame(frame)
	notifyStateContext(ctx, seam.StateTopicConversationFrames, conv, frame.ConversationSequence)
	notifyActivityContext(ctx, conv)
	if frame.SchemaVersion != seam.SchemaStreamEvent {
		// A lifecycle frame (accepted, result) can be a child's new outcome source.
		signalWork(WorkChangeTurn)
	}
	return frame, nil
}

// releaseStreamFramesLocked drops one operation's stream frames once its result
// is stored. Nothing reads them after the result: transcript hydration skips
// them for a closed operation or one with a committed pair, the UI and Discord
// render the result payload, and the join readers answer for a tool call the
// operation is making right now. Every other frame stays: accepted, result,
// error, inbox and work frames are small and other readers need them.
//
// The kept frames go into a NEW slice. snapshotJournalFrames hands the live
// slice to a transcript read, so the old backing array must never be rewritten
// in place. The result frame stays the last element, so the next sequence is
// still taken past it and no sequence is reused.
//
// Called with frameStore.mu held.
func releaseStreamFramesLocked(conv string, operationID seam.OpaqueID) (released, releasedBytes int) {
	list := frameStore.byID[conv]
	kept := make([]seam.ConversationFrame, 0, len(list))
	for _, f := range list {
		if f.OperationID == operationID && f.SchemaVersion == seam.SchemaStreamEvent {
			delete(frameStore.byKey, workFrameKey{f.OperationID, f.EventKey})
			released++
			releasedBytes += len(f.Payload)
			continue
		}
		kept = append(kept, f)
	}
	if released == 0 {
		return 0, 0
	}
	frameStore.byID[conv] = kept
	return released, releasedBytes
}

// journalFrameFor returns the frame an (operation, event key) names.
func journalFrameFor(operationID seam.OpaqueID, eventKey string) (seam.ConversationFrame, bool) {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	f, ok := frameStore.byKey[workFrameKey{operationID, eventKey}]
	return f, ok
}

// journalFramesAfter returns a conversation's frames past a sequence.
func journalFramesAfter(conversationID string, after int64) []seam.ConversationFrame {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	var out []seam.ConversationFrame
	for _, f := range frameStore.byID[conversationID] {
		if f.ConversationSequence > after {
			out = append(out, f)
		}
	}
	return out
}

// snapshotJournalFrames captures the immutable prefix that existed before a
// transcript read. Appends add to the slice beyond the captured length.
func snapshotJournalFrames(conversationID string) ([]seam.ConversationFrame, int64) {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	frames := frameStore.byID[conversationID]
	if len(frames) == 0 {
		return nil, 0
	}
	return frames, frames[len(frames)-1].ConversationSequence
}

// journalLatestSequence is the conversation's newest frame sequence (0: none).
func journalLatestSequence(conversationID string) int64 {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	if fs := frameStore.byID[conversationID]; len(fs) > 0 {
		return fs[len(fs)-1].ConversationSequence
	}
	return 0
}

// operationFrames returns one operation's frames of a schema, in sequence order.
func operationFrames(operationID seam.OpaqueID, schema string) []seam.ConversationFrame {
	frameStore.mu.Lock()
	var out []seam.ConversationFrame
	for key, f := range frameStore.byKey {
		if key.operation == operationID && f.SchemaVersion == schema {
			out = append(out, f)
		}
	}
	frameStore.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ConversationSequence < out[j].ConversationSequence })
	return out
}

// operationStreamHead is the newest stream-event sequence of an operation (0:
// none yet). Working turns capture it as their stream coverage.
func operationStreamHead(operationID seam.OpaqueID) int64 {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	var head int64
	for key, f := range frameStore.byKey {
		if key.operation == operationID && f.SchemaVersion == seam.SchemaStreamEvent && f.ConversationSequence > head {
			head = f.ConversationSequence
		}
	}
	return head
}

// frameCount is the number of frames the process holds.
func frameCount() int64 {
	frameStore.mu.Lock()
	defer frameStore.mu.Unlock()
	return int64(len(frameStore.byKey))
}

// recordActionFrame feeds the recent-actions recorder: tool start/completion
// stream frames, and the outcome of the operation's terminal result.
func recordActionFrame(frame seam.ConversationFrame) {
	switch {
	case frame.SchemaVersion == seam.SchemaStreamEvent:
		var head struct {
			EventType seam.StreamEventType `json:"event_type"`
		}
		if json.Unmarshal(frame.Payload, &head) != nil ||
			(head.EventType != seam.StreamToolStarted && head.EventType != seam.StreamToolCompleted) {
			return
		}
		var event seam.StreamEvent
		if err := json.Unmarshal(frame.Payload, &event); err != nil {
			slog.Warn("action frame unreadable", "effect", "the action log omits this tool event", "module", "conversation", "operation_id", frame.OperationID,
				"conversation_id", frame.ConversationID, "sequence", frame.ConversationSequence, "cause", err.Error())
			return
		}
		actionlog.Default.Record(string(frame.ConversationID), string(frame.OperationID), event)
	case frame.EventKey == "result" && frame.SchemaVersion == seam.SchemaResult:
		var result struct {
			Outcome seam.Outcome `json:"outcome"`
		}
		if err := json.Unmarshal(frame.Payload, &result); err != nil || result.Outcome == "" {
			slog.Warn("action frame outcome unreadable", "effect", "the action log does not record this operation's outcome", "module", "conversation", "operation_id", frame.OperationID,
				"conversation_id", frame.ConversationID, "sequence", frame.ConversationSequence)
			return
		}
		actionlog.Default.EndOperation(string(frame.OperationID), string(result.Outcome))
	}
}
