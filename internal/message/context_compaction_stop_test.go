package message

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type noCheckpointStore struct{ *fakeStore }

func (noCheckpointStore) LoadContextCheckpoint(context.Context, seam.ContextCheckpointTarget) (*seam.ContextCheckpoint, error) {
	return nil, nil
}

func (noCheckpointStore) SaveContextCheckpoint(context.Context, seam.ContextCheckpointTarget, seam.ContextCheckpoint) error {
	return nil
}

// A Stop while the first summary request still waits for its provider pace ends
// the compaction as stopped, and the turn does not count as sent.
func TestCompactionStoppedBeforeFirstRequestIsNotSent(t *testing.T) {
	logs := &continuationLog{}
	binding := testBinding()
	pacer := newProviderPacer(0)
	pacer.routes[providerKey(binding)] = providerPaceState{blockedUntil: time.Now().Add(time.Hour)}
	a := &Authority{requestPacer: pacer, store: noCheckpointStore{newFakeStore()},
		usageStore: struct{ seam.UsageWriter }{}, log: slog.New(slog.NewJSONHandler(logs, nil))}
	cmd := newTestCommand("conversation-1", "head-1", 1)
	job := &dispatchJob{op: &opState{operationID: "op-1", forceContextSummary: true}, cmd: cmd, binding: binding, provider: providerSnapshot{hasMetadata: true}}
	answer := seam.TextContent("an answer")
	req := seam.DispatchRequest{Binding: binding, Command: cmd, History: seam.Transcript{
		Conversation: seam.Conversation{ConversationID: cmd.ConversationID, HeadID: cmd.ConversationHeadID, Generation: 1},
		Entries: []seam.TranscriptEntry{{ConversationGeneration: 1, MessageID: "message-1", Input: seam.TextContent("a question"),
			Response: &answer, Outcome: seam.OutcomeCompleted, CreatedAt: time.Now()}}}}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		for ctx.Err() == nil && pacer.activeWait("op-1") == nil {
			time.Sleep(time.Millisecond)
		}
		stop()
	}()
	adapter := &fakeAdapter{}
	var budget *seam.DispatchContextBudget
	_, err := a.prepareHostContext(ctx, job, adapter, req, &budget)
	if err == nil {
		t.Fatal("the stopped compaction returned no error")
	}
	if _, waited := logs.find("message: provider route cooldown wait"); !waited || adapter.callCount() != 0 {
		t.Fatalf("not stopped in the pace wait: waited=%v, provider calls=%d, error=%v", waited, adapter.callCount(), err)
	}
	if ended, _ := logs.find("message: context compaction ended"); ended["outcome"] != "cancelled" {
		t.Fatalf("the compaction did not end as stopped: %+v", ended)
	}
	if job.possibleProviderEffect {
		t.Fatal("a turn stopped before any request was sent counts as sent")
	}
}
