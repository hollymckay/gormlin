package message

// toolloop_batch_test.go — one provider batch's concurrent ordering. Bug
// gormlin_bugs:426: the calls of one tool_use outcome ran one at a time, so a
// call that took no time waited behind a 21 s one. These tests use a fake
// registry and channels, never a long sleep, so the ordering is observed
// rather than timed. The two order rules (turn end, repeated failure) are
// pinned in toolloop_batch_order_test.go.

import (
	"bytes"
	"context"

	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// batchProbeSink reports every retained tool.completed frame as it lands, so a
// test can tell which call finished first without polling.
type batchProbeSink struct {
	fakeSink
	completed chan seam.StreamEvent
}

func (s *batchProbeSink) Emit(ev seam.StreamEvent) error {
	if ev.EventType == seam.StreamToolCompleted {
		s.completed <- ev
	}
	return s.fakeSink.Emit(ev)
}

func newBatchProbeSink() (*batchProbeSink, *sequencedSink) {
	probe := &batchProbeSink{completed: make(chan seam.StreamEvent, 8)}
	op := &opState{operationID: seam.NewOpaqueID(), traceID: seam.NewOpaqueID(), commandID: seam.NewOpaqueID()}
	cmd := seam.SendCommand{CommandID: op.commandID, MessageID: seam.NewOpaqueID()}
	return probe, newSequencedSink(probe, seam.ConfigRevisionInt(1), op, cmd, seam.NewOpaqueID())
}

// syncLogBuffer is a goroutine-safe log destination: two calls of one batch
// write their receipts from their own goroutines.
type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func textOf(block seam.ContentBlock) string {
	if block.ToolResult != nil && len(block.ToolResult.Content.Blocks) > 0 {
		return block.ToolResult.Content.Blocks[0].Text
	}
	return block.Text
}

func toolNameOf(block seam.ContentBlock) string {
	if block.ToolCall != nil {
		return block.ToolCall.Name
	}
	return ""
}

// TestToolBatchRunsIndependentCallsConcurrentlyInCallOrder is the bug's own
// acceptance case: a batch [slow call, fast call] must finish the fast call
// while the slow one is still running, and still return its results in the
// order the model asked for them.
func TestToolBatchRunsIndependentCallsConcurrentlyInCallOrder(t *testing.T) {
	var eventMu sync.Mutex
	var callEvents []diag.UnitEvent
	fastUnitEnded := make(chan struct{})
	diag.SetUnitListener(func(ev diag.UnitEvent) {
		if ev.Kind == UnitKindToolCall {
			eventMu.Lock()
			callEvents = append(callEvents, ev)
			eventMu.Unlock()
			if field(ev, "tool_call_id").String() == "call-fast" {
				close(fastUnitEnded)
			}
		}
	})
	t.Cleanup(func() { diag.SetUnitListener(nil) })
	probe, wrapped := newBatchProbeSink()
	logs := &syncLogBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	registry := tools.NewRegistry()
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	registry.Register(tools.ToolDefinition{Name: "slow_batch"}, func(context.Context, tools.ToolCall) (string, error) {
		close(slowStarted)
		<-releaseSlow
		return "slow result", nil
	})
	registry.Register(tools.ToolDefinition{Name: "fast_batch"}, func(context.Context, tools.ToolCall) (string, error) {
		return "fast result", nil
	})

	type batchRun struct {
		outcome ToolLoopOutcome
		parts   []seam.ContentBlock
		err     error
	}
	run := make(chan batchRun, 1)
	go func() {
		outcome, parts, err := RunToolLoop(fullTierCtx(), ToolLoopParams{
			Sink: wrapped, Registry: registry, Log: log,
			Redispatch: func(context.Context, []seam.ContentBlock) (ToolLoopOutcome, error) {
				return ToolLoopOutcome{StopReason: StopReasonEndTurn}, nil
			},
		}, ToolLoopOutcome{StopReason: StopReasonToolUse, ToolCalls: []tools.ToolCall{
			{ID: "call-slow", Name: "slow_batch"},
			{ID: "call-fast", Name: "fast_batch"},
		}})
		run <- batchRun{outcome: outcome, parts: parts, err: err}
	}()

	<-slowStarted // the batch is live and the slow call is inside its handler
	select {
	case ev := <-probe.completed:
		if ev.ToolEvent == nil || string(ev.ToolEvent.ToolCallID) != "call-fast" {
			t.Fatalf("first tool.completed = %+v, want the fast call (the slow call cannot have finished yet: its handler is blocked)", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fast call never finished while the slow call was running: the batch ran its calls one at a time (gormlin_bugs:426)")
	}
	select {
	case <-fastUnitEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("the fast tool.call unit did not end while the slow handler was blocked")
	}
	close(releaseSlow)

	result := <-run
	if result.err != nil {
		t.Fatalf("RunToolLoop returned err %v", result.err)
	}
	if result.outcome.StopReason != StopReasonEndTurn {
		t.Fatalf("final StopReason = %q, want %q", result.outcome.StopReason, StopReasonEndTurn)
	}
	if len(result.parts) != 4 {
		t.Fatalf("parts = %v, want 4 (one tool_use + tool_result per call)", result.parts)
	}
	if toolNameOf(result.parts[0]) != "slow_batch" || toolNameOf(result.parts[2]) != "fast_batch" {
		t.Fatalf("parts are not in call order: %q, %q", toolNameOf(result.parts[0]), toolNameOf(result.parts[2]))
	}
	if got := textOf(result.parts[1]); got != "slow result" {
		t.Fatalf("first result = %q, want the slow call's result", got)
	}
	if got := textOf(result.parts[3]); got != "fast result" {
		t.Fatalf("second result = %q, want the fast call's result", got)
	}

	// The stream keeps its own order: both started frames first, in call
	// order, then completions as they happened -- with consecutive sequences,
	// which is the sink's host-event lock doing its job.
	_, stream, _, _ := probe.snapshot()
	if len(stream) != 4 {
		t.Fatalf("emitted %d stream events, want 4 (2 started, 2 completed)", len(stream))
	}
	wantTypes := []seam.StreamEventType{seam.StreamToolStarted, seam.StreamToolStarted, seam.StreamToolCompleted, seam.StreamToolCompleted}
	wantIDs := []string{"call-slow", "call-fast", "call-fast", "call-slow"}
	for i, ev := range stream {
		if ev.EventType != wantTypes[i] {
			t.Fatalf("stream[%d].EventType = %q, want %q", i, ev.EventType, wantTypes[i])
		}
		if ev.ToolEvent == nil || string(ev.ToolEvent.ToolCallID) != wantIDs[i] {
			t.Fatalf("stream[%d] call id = %+v, want %q", i, ev.ToolEvent, wantIDs[i])
		}
		if ev.Sequence != int64(i) {
			t.Fatalf("stream[%d].Sequence = %d, want %d", i, ev.Sequence, i)
		}
	}

	// Unit events are the canonical witness: the fast call ends while the slow
	// call is still blocked, and its event precedes the slow call's event.
	eventMu.Lock()
	ended := append([]diag.UnitEvent(nil), callEvents...)
	eventMu.Unlock()
	if len(ended) != 2 || field(ended[0], "tool_call_id").String() != "call-fast" || field(ended[1], "tool_call_id").String() != "call-slow" {
		t.Fatalf("tool.call unit end order = %v; want fast then slow", ended)
	}
	printed := logs.String()
	if !strings.Contains(printed, `"message: tool batch scheduled"`) || !strings.Contains(printed, `"decision":"parallel"`) {
		t.Fatalf("no parallel batch receipt:\n%s", printed)
	}
}
