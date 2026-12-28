package message

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// dispatchProviderRounds owns the provider/tool continuation under one accepted
// operation. Initialization and terminal publication stay with runDispatch.
func (a *Authority) dispatchProviderRounds(dispatchCtx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, wrapped *sequencedSink, working *seam.WorkingTurnSequence, ordinaryWorking bool) (seam.DispatchOutcome, []seam.ContentBlock, error) {
	op, cmd := job.op, job.cmd
	log := a.logWith(op.operationID, op.traceID)
	if err := a.useCurrentAccess(job, &req); err != nil {
		started := false
		return seam.DispatchOutcome{Started: &started}, nil, err
	}
	if req.Binding.ExecutionMode == seam.ExecutionModeNativeAgent && req.PermissionTier.Tier == seam.PermissionTierProject && a.readProjectBoundary != nil {
		boundary, err := a.readProjectBoundary(dispatchCtx, req.WorkspaceRoot, op.standingAgentID)
		if err != nil {
			log.Warn("Project read boundary unavailable", "receipt", true, "cause_type", "project_boundary_unavailable", "cause", err)
		}
		req.ProjectReadBoundary = boundary
	}
	if ordinaryWorking {
		// A restored request is detached checkpoint data. Every round must
		// append to the operation-owned journal also published in its result;
		// dispatchWithUsage creates the detached provider view at its boundary.
		req.WorkingTurns = working
	}
	job.policyStream = wrapped
	a.openControlledCompactionCard(dispatchCtx, job, wrapped)
	defer func() { a.closeControlledCompactionCard(op, dispatchCtx.Err() != nil) }()
	responseParts := append([]seam.ContentBlock(nil), job.policyResponseParts...)
	outcome, dispatchErr := a.dispatchWithOverflowRecovery(dispatchCtx, job, adapter, req, wrapped)
	if job.policySuspended {
		return outcome, responseParts, dispatchErr
	}

	// Tool round-trip hook (toolloop.go): a tool_use stop means the host runs
	// the provider's calls and re-issues the SAME operation with the
	// accumulated tool_call/tool_result parts appended. responseParts
	// assembles the ONE assistant row this operation generation commits, in
	// stream order: each provider turn's coalesced text (drained from
	// wrapped) followed by that iteration's tool parts. All of this state is
	// owned by this worker goroutine — RunToolLoop calls Redispatch
	// synchronously on it — so no lock guards responseParts or the two
	// cursors.
	if dispatchErr == nil && outcome.StopReason == seam.StopReasonToolUse && a.toolRegistry != nil {
		wireSeen := 0
		boundarySeen := 0
		lookupCtx, endLookups := context.WithCancel(dispatchCtx)
		defer func() {
			endLookups()
			a.dropToolPalace(job)
		}()
		looped, loopParts, toolErr := RunToolLoop(dispatchCtx, ToolLoopParams{
			OperationID: op.operationID, MessageID: cmd.MessageID,
			Sink: wrapped, Registry: a.toolRegistry, Log: log, Loader: job.toolLoad,
			UnitLog: a.log, TraceID: op.traceID,
			HostShutdownStarted: func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				return op.shutdownCancellation
			},
			OnBatch: func(calls []tools.ToolCall) {
				// Only an ordinary turn has a tool result the host can add to.
				if ordinaryWorking {
					a.startToolPalaceLookup(lookupCtx, job, calls)
				}
			},
			BeforeRedispatch: func(boundaryCtx context.Context, parts []seam.ContentBlock, round seam.DispatchOutcome) error {
				var newBlocks []seam.ContentBlock
				if ordinaryWorking {
					newText := wrapped.drainContent()
					responseParts = append(responseParts, newText...)
					newBlocks = append(newBlocks, newText...)
				}
				newBlocks = append(newBlocks, parts[boundarySeen:]...)
				boundarySeen = len(parts)
				a.noteSummaryRoundWork(op, newBlocks)
				if a.contextBoundaryRequested(op) {
					if ordinaryWorking {
						if err := a.ordinaryRecordRound(boundaryCtx, job, working, ordinaryRoundBlocks(round, newBlocks)); err != nil {
							return err
						}
					}
					return errContextRolloverBoundary
				}
				if err := a.ordinaryToolBoundary(boundaryCtx, job, working, ordinaryRoundBlocks(round, newBlocks)); err != nil {
					return err
				}
				return nil
			},
			Redispatch: func(rctx context.Context, parts []seam.ContentBlock) (ToolLoopOutcome, error) {
				// parts is CUMULATIVE across iterations; append only the new
				// pairs to the request and the row assembly, or a second
				// iteration would duplicate the first one's blocks.
				if !ordinaryWorking {
					responseParts = append(responseParts, wrapped.drainContent()...)
				}
				responseParts = append(responseParts, parts[wireSeen:]...)
				if !ordinaryWorking {
					// Legacy/native adapters receive the accumulated wire blocks
					// through their original request shape. Ordinary adapters use
					// the durable WorkingTurns journal instead; accepted Input is
					// immutable for that path.
					req.Command.Input.Blocks = append(req.Command.Input.Blocks, parts[wireSeen:]...)
				}
				wireSeen = len(parts)
				a.deliverToolPalace(job, &req)
				if err := a.useCurrentAccess(job, &req); err != nil {
					return ToolLoopOutcome{}, err
				}
				job.policyResponseParts = append([]seam.ContentBlock(nil), responseParts...)
				// Adapters number their emissions from 0 per Dispatch, but the
				// operation's stream continues across redispatches; offset the
				// continuation turn onto the operation-wide sequence.
				o, derr := a.dispatchWithOverflowRecovery(rctx, job, adapter, req, wrapped)
				return ToolLoopOutcome{UsageAttemptID: job.currentUsageAttemptID, Model: job.currentAttemptModel, Route: job.currentAttemptRoute, DispatchOutcome: o, StopReason: StopReason(o.StopReason), ToolCalls: toolCallsForRegistry(o.ToolCalls)}, derr
			},
		}, ToolLoopOutcome{UsageAttemptID: job.currentUsageAttemptID, Model: job.currentAttemptModel, Route: job.currentAttemptRoute, DispatchOutcome: outcome, StopReason: StopReason(outcome.StopReason), ToolCalls: toolCallsForRegistry(outcome.ToolCalls)})
		if job.policySuspended {
			return looped.DispatchOutcome, responseParts, toolErr
		}
		a.returnUnsentBoundary(dispatchCtx, job)
		if errors.Is(toolErr, errContextRolloverBoundary) {
			toolErr = nil
			looped.DispatchOutcome.StopReason = seam.StopReasonEndTurn
			looped.DispatchOutcome.ToolCalls = nil
			looped.DispatchOutcome.TerminalEventType = seam.StreamMessageCompleted
		}
		if looped.LoopStopped {
			looped.DispatchOutcome.StopReason = seam.StopReasonEndTurn
			looped.DispatchOutcome.ToolCalls = nil
		}
		// A loop that ended without a final redispatch (cancel between
		// iterations or a real failure) still produced parts; keep them so the
		// retained partial outcome can preserve earlier work at terminalization.
		if ordinaryWorking && boundarySeen < len(loopParts) {
			// A cancelled tool round still produced real text/results. Retain
			// them before partial commit, in the same order offered next turn.
			text := wrapped.drainContent()
			responseParts = append(responseParts, text...)
			unrecorded := append(append([]seam.ContentBlock(nil), text...), loopParts[boundarySeen:]...)
			if retainErr := a.ordinaryRecordRound(dispatchCtx, job, working, unrecorded); retainErr != nil {
				toolErr = retainErr
			}
		}
		responseParts = append(responseParts, loopParts[wireSeen:]...)
		outcome, dispatchErr = looped.DispatchOutcome, toolErr
	}
	// Final turn's streamed text — also the whole row on the no-tool path.
	finalBlocks := wrapped.drainContent()
	if notice := a.childStopNotice(op); notice != "" {
		finalBlocks = append(finalBlocks, seam.ContentBlock{Type: seam.ContentBlockText, Text: notice})
	}
	responseParts = append(responseParts, finalBlocks...)
	finalAdapter := adapter
	if job.policyRuntime != nil {
		finalAdapter = job.provider.adapter
	}
	if err := a.ordinaryRecordAssistant(dispatchCtx, job, req.WorkingTurns, ordinaryFinalBlocks(finalAdapter, outcome, finalBlocks)); err != nil {
		dispatchErr = err
	}
	if ordinaryWorking && dispatchErr == nil && job.lastProviderEndTurn {
		job.finalAssistantReport = ordinaryFinalAssistantReport(req.WorkingTurns, job.finalWorkingStart)
	}
	return outcome, responseParts, dispatchErr
}
