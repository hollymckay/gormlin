package message

// toolloop_batch.go runs ONE provider tool batch: the calls a single tool_use
// outcome asked for, inside one iteration of RunToolLoop (toolloop.go).
//
// Bug gormlin_bugs:426: the loop ran those calls one at a time, so a call that
// took no time waited behind a 21 s one (gormlin.log.jsonl 15:42:08 -- exec
// done 21276 ms, tool_search done 0 ms at the same instant). Independent calls
// now run concurrently. What stays in the model's original call order is
// everything the transcript depends on: the tool.started frames, the parts,
// and the repeated-failure observation.
//
// A batch that restarts an MCP server must disable it before enabling it.
// A batch carrying a turn-ending call also runs serially. ToolResult.EndTurn
// means "the following calls did not run", which cannot be known before the
// call runs, so such a batch keeps the strict serial order and the not-run
// rule stays true. internal/tools/plan's PlanHandler is the only handler that
// sets EndTurn (internal/tools/plan/family.go).
//
// Concurrency rules:
//   - each call has its own callCtx, budget and writer stamp, derived from the
//     batch's ctx, so cancelling the turn cancels every call still in flight;
//   - stream emits are serialized on the sink's host-event lock (seqMu, the
//     lock toolloop_progress.go already uses), never the calls;
//   - a panic in one call is that call's error result, never the batch's;
//   - each call's tool.completed frame and its "message: tool call completed"
//     receipt are emitted when THAT call finishes, which is what makes the fix
//     visible in gormlin.log.jsonl;
//   - when the first call is done, a foreground command that still runs moves
//     to the background (seam.BatchFirstDone, internal/jobcontrol/batch_move.go),
//     so the batch does not wait for it.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	plantool "github.com/jeffpierce/gormlin/internal/tools/plan"
)

const (
	batchModeParallel = "parallel"
	batchModeSerial   = "serial"
	// batchCauseTurnEnd is why a batch takes the serial path.
	batchCauseTurnEnd = "batch_carries_turn_ending_call"

	batchStopTurnEnded       = "turn_ended"
	batchStopRepeatedFailure = "repeated_failure"

	// The two not-run reasons are the exact text the model receives, so a
	// stopped call is never left without a result.
	notRunTurnEnded       = "Not run because an earlier tool call in this turn ended the turn."
	notRunRepeatedFailure = "Not run because the repeated failing tool call loop was stopped."
)

// toolBatchOutcome is one batch's contribution to the operation: the parts to
// append in call order, whether the loop must stop after this batch, and any
// host-side failure that ends the operation.
type toolBatchOutcome struct {
	parts   []seam.ContentBlock
	stopped bool
	err     error
}

// runToolBatch executes exactly one batch and returns its parts. outcome is
// only touched for the two order rules' LoopStopped mark, which the caller
// reads to decide whether to redispatch.
func (p ToolLoopParams) runToolBatch(ctx context.Context, calls []tools.ToolCall, iteration int, failures *toolFailureRun, outcome *ToolLoopOutcome, log *slog.Logger) toolBatchOutcome {
	mode, _ := p.scheduleBatch(ctx, calls, iteration, log)
	if mode == batchModeSerial {
		return p.runToolBatchSerial(ctx, calls, iteration, failures, outcome, log)
	}
	return p.runToolBatchParallel(ctx, calls, iteration, failures, outcome, log)
}

// A concurrent enable can return the old connected generation just before
// disable retires it. Match the named server even across intervening calls.
func batchRestartsMCP(calls []tools.ToolCall) bool {
	disabled := make(map[string]bool)
	for _, call := range calls {
		if call.Name != "mcp" {
			continue
		}
		var req struct {
			Action string `json:"action"`
			Server string `json:"server_name"`
		}
		if json.Unmarshal(call.Arguments, &req) != nil || req.Server == "" {
			continue
		}
		switch req.Action {
		case "disable":
			disabled[req.Server] = true
		case "enable":
			if disabled[req.Server] {
				return true
			}
		}
	}
	return false
}

// scheduleBatch decides how one batch runs and records the decision. A batch
// of one call has no scheduling decision to witness, so only a multi-call
// batch gets the receipt.
func (p ToolLoopParams) scheduleBatch(ctx context.Context, calls []tools.ToolCall, iteration int, log *slog.Logger) (string, string) {
	mode, cause := batchModeParallel, ""
	for _, call := range calls {
		if call.Name == plantool.PlanToolName {
			mode, cause = batchModeSerial, batchCauseTurnEnd
			break
		}
	}
	if len(calls) < 2 {
		if len(calls) == 1 {
			return batchModeSerial, cause
		}
		return mode, cause
	}
	if mode == batchModeParallel && batchRestartsMCP(calls) {
		mode, cause = batchModeSerial, "mcp_disable_before_enable"
	}
	names := make([]string, len(calls))
	for i, call := range calls {
		names[i] = safeToolLabel(call.Name)
	}
	attrs := []any{"decision_point", "tool_batch", "decision", mode, "batch_size", len(calls),
		"tools", strings.Join(names, ","), "iteration", iteration}
	if cause != "" {
		attrs = append(attrs, "cause", cause)
	}
	diag.Receipt(log).InfoContext(ctx, "message: tool batch scheduled", attrs...)
	return mode, cause
}

// runToolBatchSerial starts each call only after the previous one
// finished, so EndTurn (and the repeated-failure stopper) can still skip the
// calls that have not started.
func (p ToolLoopParams) runToolBatchSerial(ctx context.Context, calls []tools.ToolCall, iteration int, failures *toolFailureRun, outcome *ToolLoopOutcome, log *slog.Logger) toolBatchOutcome {
	var parts []seam.ContentBlock
	for callIndex, call := range calls {
		result, stop, repeats, err := p.runToolCall(ctx, call, iteration, len(calls)-callIndex-1, *outcome, failures, log, false)
		if err != nil {
			return toolBatchOutcome{parts: parts, err: err}
		}
		parts = append(parts, toolCallBlock(call), toolResultBlock(result))
		if stop == callEndedTurn {
			parts = appendNotRun(parts, calls[callIndex+1:], notRunTurnEnded)
			outcome.LoopStopped = true
			return toolBatchOutcome{parts: parts, stopped: true}
		}
		if stop == callRepeatedFailure {
			parts = append(parts, seam.ContentBlock{Type: seam.ContentBlockText, Text: repeatedToolFailureNotice(call.Name, repeats)})
			parts = appendNotRun(parts, calls[callIndex+1:], notRunRepeatedFailure)
			outcome.LoopStopped = true
			return toolBatchOutcome{parts: parts, stopped: true}
		}
	}
	return toolBatchOutcome{parts: parts}
}

// runToolBatchParallel runs every call of the batch at once. The started
// frames go out first, in call order, before any call can finish; then each
// call reports as it completes.
func (p ToolLoopParams) runToolBatchParallel(ctx context.Context, calls []tools.ToolCall, iteration int, failures *toolFailureRun, outcome *ToolLoopOutcome, log *slog.Logger) toolBatchOutcome {
	for _, call := range calls {
		if err := p.emitToolStartedOrdered(call); err != nil {
			p.recordToolStartedRetentionFailure(ctx, call, iteration, *outcome, err)
			return toolBatchOutcome{err: fmt.Errorf("tool.started retention: %w", err)}
		}
	}
	// firstDone tells every call of the batch that one of them has finished,
	// so a foreground command still running in another call can move to the
	// background instead of holding the finished results back.
	firstDone := make(chan struct{})
	var firstDoneOnce sync.Once
	batchCtx := seam.WithBatchFirstDone(ctx, firstDone)
	executions := make([]toolCallExecution, len(calls))
	var wg sync.WaitGroup
	for index, call := range calls {
		wg.Add(1)
		go func(index int, call tools.ToolCall) {
			defer wg.Done()
			var callFailures toolFailureRun
			result, _, _, err := p.runToolCall(batchCtx, call, iteration, 0, *outcome, &callFailures, log, true)
			firstDoneOnce.Do(func() { close(firstDone) })
			executions[index] = toolCallExecution{call: call, result: result, retentionErr: err}
		}(index, call)
	}
	wg.Wait()
	return p.assembleBatch(ctx, executions, failures, outcome, log)
}

// assembleBatch places a parallel batch's finished calls into parts, in call
// order, and applies the two order rules to their results. Every call in the
// batch already ran, so a rule can stop the loop after the batch but can never
// mark a call "not run": each call reports its real result.
func (p ToolLoopParams) assembleBatch(ctx context.Context, executions []toolCallExecution, failures *toolFailureRun, outcome *ToolLoopOutcome, log *slog.Logger) toolBatchOutcome {
	var parts []seam.ContentBlock
	stopCause, stopTool, stopRepeats := "", "", 0
	for _, exec := range executions {
		if exec.retentionErr != nil {
			// A result whose tool.completed frame was not retained must not enter
			// the accumulated row: the row and the stream would disagree. As in
			// the serial path, the batch stops here and the operation ends in
			// error -- the calls after it did run, but their frames cannot be
			// trusted either once the stream has refused one.
			return toolBatchOutcome{parts: parts, err: fmt.Errorf("tool.completed retention: %w", exec.retentionErr)}
		}
		parts = append(parts, toolCallBlock(exec.call), toolResultBlock(exec.result))
		if stopCause != "" {
			continue // already stopping; the remaining calls ran and still report
		}
		if exec.result.EndTurn && !exec.result.IsError {
			stopCause, stopTool = batchStopTurnEnded, exec.call.Name
			continue
		}
		if repeats, stopLoop := failures.observe(exec.call, exec.result); stopLoop {
			stopCause, stopTool, stopRepeats = batchStopRepeatedFailure, exec.call.Name, repeats
		}
	}
	switch stopCause {
	case batchStopTurnEnded:
		// Unreachable for today's catalog (the only turn-ending call is plan,
		// and a batch carrying it is serial). Kept honest for a future
		// turn-ending tool: say the calls already ran instead of inventing a
		// not-run mark for a call that produced a result.
		diag.Receipt(log).InfoContext(ctx, "message: tool batch ended the turn after the batch ran",
			"decision_point", "tool_batch", "decision", "stop_redispatch", "cause", "turn_ended_in_parallel_batch",
			"tool", safeToolLabel(stopTool), "calls_ran", len(executions))
	case batchStopRepeatedFailure:
		parts = append(parts, seam.ContentBlock{Type: seam.ContentBlockText, Text: repeatedToolFailureNotice(stopTool, stopRepeats)})
		logRepeatedFailureStop(ctx, p, stopTool, stopRepeats, len(executions), log)
	default:
		return toolBatchOutcome{parts: parts}
	}
	outcome.LoopStopped = true
	return toolBatchOutcome{parts: parts, stopped: true}
}

// logRepeatedFailureStop is the stopper's receipt for both orderings.
func logRepeatedFailureStop(ctx context.Context, p ToolLoopParams, toolName string, repeats, batchSize int, log *slog.Logger) {
	diag.Receipt(log).InfoContext(ctx, "message: repeated failing tool call stopped",
		"module", string(seam.ModuleMessage), seam.LogKeyOperationID, string(p.OperationID), "decision_point", "tool_round",
		"decision", "stop_redispatch", "cause", "identical_tool_failure_repeated",
		"tool", safeToolLabel(toolName), "repeated_count", repeats, "threshold", repeatedToolFailureLimit,
		"calls_in_batch", batchSize)
}
