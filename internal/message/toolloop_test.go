package message

import (
	"context"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// newTestSink builds a *sequencedSink over a fresh fakeSink and a minimal
// opState/SendCommand pair, exactly what dispatch.go builds before calling
// adapter.Dispatch.
func newTestSink() (*fakeSink, *sequencedSink) {
	fs := &fakeSink{}
	op := &opState{operationID: seam.NewOpaqueID(), traceID: seam.NewOpaqueID(), commandID: seam.NewOpaqueID()}
	cmd := seam.SendCommand{CommandID: op.commandID, MessageID: seam.NewOpaqueID()}
	wrapped := newSequencedSink(fs, seam.ConfigRevision{}, op, cmd, seam.NewOpaqueID())
	return fs, wrapped
}

// fullTierCtx carries the resolved tier a real dispatch freezes; a context
// without one is refused by the tool gate.
func fullTierCtx() context.Context {
	return tools.WithExecutionContext(context.Background(), tools.ExecutionContext{
		PermissionTier: seam.ResolvedPermissionTier{Tier: seam.PermissionTierFull, Source: seam.PermissionTierSourceAdminDefault}})
}

// TestRunToolLoopHasNoIterationCap protects the project lead's 2026-09-24 ruling: there
// is no tool-round cap for 1.0. The former hardcoded 8-round limit killed
// real agentic turns mid-task; the loop must run well past it and end only
// when the provider stops requesting tools.
func TestRunToolLoopHasNoIterationCap(t *testing.T) {
	_, wrapped := newTestSink()
	reg := tools.NewRegistry()
	tools.RegisterClock(reg)

	const rounds = 64
	calls := 0
	p := ToolLoopParams{
		Sink:     wrapped,
		Registry: reg,
		Redispatch: func(_ context.Context, _ []seam.ContentBlock) (ToolLoopOutcome, error) {
			calls++
			if calls >= rounds {
				return ToolLoopOutcome{StopReason: StopReasonEndTurn}, nil
			}
			return ToolLoopOutcome{
				StopReason: StopReasonToolUse,
				ToolCalls:  []tools.ToolCall{tools.ClockCall("again")},
			}, nil
		},
	}
	initial := ToolLoopOutcome{
		StopReason: StopReasonToolUse,
		ToolCalls:  []tools.ToolCall{tools.ClockCall("call-1")},
	}

	final, parts, err := RunToolLoop(fullTierCtx(), p, initial)
	if err != nil {
		t.Fatalf("RunToolLoop returned err %v after %d rounds, want nil (no iteration cap)", err, calls)
	}
	if final.StopReason != StopReasonEndTurn {
		t.Fatalf("final.StopReason = %q, want %q", final.StopReason, StopReasonEndTurn)
	}
	if calls != rounds {
		t.Fatalf("redispatch called %d times, want %d", calls, rounds)
	}
	if len(parts) != 2*rounds {
		t.Fatalf("len(parts) = %d, want %d (one tool_call + tool_result per round)", len(parts), 2*rounds)
	}
}
