package message

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

func (a *Authority) runPolicyRestore(job *dispatchJob) {
	state := *job.policyRestore
	ctx, cancelCause := context.WithCancelCause(dispatchParent(job))
	cancel := func() { cancelCause(context.Canceled) }
	a.mu.Lock()
	job.op.cancelFunc = cancel
	job.op.cancelCauseFunc = cancelCause
	wasCancelled, cause := job.op.cancelRequested, job.op.cancellationCause
	a.mu.Unlock()
	defer cancel()
	if wasCancelled {
		cancelCause(cause)
	}
	timing := seam.Timing{AcceptedAt: job.acceptedAt}
	if job.dispatchStartedAt == nil {
		a.logWith(job.op.operationID, job.op.traceID).Warn("message: restored dispatch timing unavailable", "receipt", true, "cause", "legacy_checkpoint_without_dispatch_start", "effect", "receipt leaves the original dispatch start unknown")
	}
	var req seam.DispatchRequest
	var err error
	lastCause := ""
	parkID := job.op.policyParkID
	var outcome seam.DispatchOutcome
	parts := append([]seam.ContentBlock(nil), state.ResponseParts...)
	summarySent := false // the parked summary request was admitted (its grant consumed), then the summary failed
	for {
		job.policyResume, err = a.waitForPolicyPark(ctx, job, parkID)
		if err != nil {
			break
		}
		job.policyPendingRequest = nil
		req, err = a.reconstructPolicyRequest(ctx, job, state)
		if err == nil {
			toolCtx, toolCancelCause := dispatchToolContextOn(ctx, a, job)
			toolCancel := func() { toolCancelCause(context.Canceled) }
			a.applyFullAuthorityCatalog(toolCtx, job)
			execution := tools.ExecutionContextFrom(toolCtx)
			execution.Skills = job.skills
			toolCtx = tools.WithExecutionContext(toolCtx, execution)
			if state.Summary != nil {
				req, err = a.resumePolicySummary(toolCtx, job, job.provider.adapter, req, state)
				summarySent = err != nil && job.policyResume == nil
				if err == nil {
					// This exact outer request was prepared by the completed
					// summary; do not compact the same source again.
					prepared := req
					job.policyPendingRequest = &prepared
				}
			}
			if err == nil {
				ordinary := job.binding.ExecutionMode == seam.ExecutionModeOrdinary && a.live != nil
				outcome, parts, err = a.dispatchProviderRounds(toolCtx, job, job.provider.adapter, req,
					job.policyStream, job.working, ordinary)
				toolCancel()
				break
			}
			toolCancel()
		}
		// Only an unconsumed grant can wait for source/dependency repair.
		// Once admitted, a failed or ambiguous actual attempt settles normally;
		// this loop must never replay a possibly paid summary chunk.
		if job.policyResume == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || job.policySuspended {
			break
		}
		if heldSummarySettles(err) && state.Summary != nil {
			// Nothing of the parked summary was sent (the grant is unused): throw
			// it away; the turn compacts again from the conversation as it is now.
			a.logParkedSummaryDiscarded(job, parkID, "resume", err)
			state.Summary = nil
			continue
		}
		if heldSummarySettles(err) {
			if !isTypedError(err) { // a raw framing error settles as the typed context_summary_failed
				err = contextPreparationFailure(err, job.usageAttemptIDs)
			}
			a.logHeldSummaryCannotResume(job, parkID, err)
			break
		}
		if err = a.waitPolicyDependency(ctx, job, parkID, err, &lastCause); err != nil {
			break
		}
	}
	if job.policySuspended {
		endSuspendedTurn(job, time.Now()) // the durable park stays resumable; only this process's segment ends
		return
	}
	if err != nil && outcome.Started == nil {
		started := false
		outcome.Started = &started
	}
	if summarySent && !isTypedError(err) && ctx.Err() == nil {
		err = errors.Join(parkedSummarySentFailure(err, ctx), err) // keeps the raw cause for the receipts
	}
	timing.DispatchStartedAt = job.dispatchStartedAt
	a.finishProviderDispatch(ctx, job, job.policyStream, job.provider.credential, outcome, parts, err, timing)
}

func (a *Authority) reconstructPolicyRequest(ctx context.Context, job *dispatchJob, state policyCheckpointState) (seam.DispatchRequest, error) {
	var zero seam.DispatchRequest
	if job.policyAccepted == nil {
		return zero, errors.New("message: original policy acceptance is unavailable")
	}
	if err := a.restorePolicyDefinitions(ctx, job, state); err != nil {
		return zero, err
	}
	canonical := state.Canonical
	if state.Outer != nil {
		canonical = *state.Outer
	}
	// The parked request saved the history it was built from; the restored
	// turn uses it as is, without rereading or comparing the transcript.
	history := canonical.History
	a.logWith(job.op.operationID, job.op.traceID).InfoContext(ctx, "message: policy restore uses the parked history", "receipt", true,
		"decision_point", "policy_restore_history", "conversation_id", job.cmd.ConversationID,
		"floor_generation", history.HistoryFloor, "entries", len(history.Entries), "head_generation", history.Conversation.Generation)
	var goalHistory map[seam.OpaqueID][]seam.GoalControlEvent
	var err error
	if state.Summary != nil && !state.Summary.WithoutGoalControlHistory {
		// A saved summary cursor must reproduce its exact source digest,
		// which includes the historical control blocks.
		goalHistory, err = a.goalControlHistory(ctx, history, job.cmd)
		if err != nil {
			// The typed error carries only the bounded cause; log the full redacted
			// one here, while the raw error is still in hand (gormlin_bugs:291). The
			// restore loop retries every second; log only when the cause changes.
			cause, causeBytes, causeTruncated := policyCauseReceipt(err)
			if cause != job.policyRestoreCause {
				job.policyRestoreCause = cause
				a.logWith(job.op.operationID, job.op.traceID).Warn("message: saved summary source could not be reconstructed", "receipt", true,
					"decision_point", "policy_summary_goal_control_history", "operation_id", job.op.operationID, "conversation_id", job.cmd.ConversationID,
					"cause_type", typedCauseType(err), "cause", cause, "cause_bytes", causeBytes, "cause_truncated", causeTruncated,
					"effect", "the parked turn is not resumed from this source; the bounded cause goes to the dependency wait")
			}
			return zero, policyUnavailable("policy_summary_goal_control_history",
				fmt.Sprintf("Could not reconstruct the saved summary source for conversation %s", job.cmd.ConversationID), err)
		}
	}
	settings := seam.CloneModelRequestSettings(job.op.requestSettings)
	req := seam.DispatchRequest{Command: job.cmd, History: canonical.History, WorkingTurns: job.working,
		AssignedWorktree: job.op.assignedWorktree(),
		StreamID:         state.Stream.StreamID, Binding: job.binding, RouteModel: job.routeModel,
		AgentDefinition: job.agentDefinition, RequestSettings: settings, MaxTokens: settings.MaxTokens,
		Temperature: settings.Temperature, ReasoningEffort: settings.Effort, WorkspaceRoot: job.op.workspaceRoot,
		PermissionTier:   job.op.permissionTier,
		GoalInstructions: acceptedGoalInstructions(job.op.goalExecution), SkillsIndex: skillsIndex(job.skills), RelatedGoalContext: cloneRelatedGoalContexts(job.op.relatedGoalContext),
		HostGoalControlEvents: job.op.goalControlEvents, HostGoalControlHistory: goalHistory}
	if err = a.renewPolicyRuntime(ctx, job, &req); err != nil {
		return zero, err
	}
	if job.binding.ExecutionMode == seam.ExecutionModeNativeAgent {
		if err = a.restorePolicyNativeControl(ctx, job, &req, state.Pending); err != nil {
			return zero, err
		}
		// Canonical history remains original; callbacks reflect the qualified
		// pending native decision, including already-confirmed compaction.
		canonical.Continuation = state.Pending.Continuation
		canonical.InstructionRefs = state.Pending.InstructionRefs
	}
	req, err = restorePolicyRequest(canonical, req)
	if err != nil {
		return zero, err
	}
	if req.Keyframe == "" && state.PalaceContext != "" {
		// Older checkpoint records retained only appended Palace context. Reuse
		// those exact bytes; never invent a timestamp for an already-sent turn.
		req.Keyframe = state.PalaceContext
	}
	job.keyframe = &harnessKeyframeParts{stamp: req.Keyframe, sent: true,
		appends: cloneHostPromptAppends(req.HostPromptAppends), relatedGoalContextAppended: state.RelatedGoalContextAppended}
	appendRelatedGoalPrompt(job, &req)
	if state.Summary == nil {
		req.HostGoalControlHistory = a.replayGoalControlHistory(ctx, history, job.cmd)
	}
	if state.Outer == nil {
		// A dispatch park: its exact prepared boundary is sent as is. A summary
		// park without its summary leaves preparation to compact again.
		prepared, restoreErr := restorePolicyRequest(state.Pending, req)
		if restoreErr != nil {
			return zero, restoreErr
		}
		prepared.HostGoalControlHistory = req.HostGoalControlHistory
		if job.binding.ExecutionMode == seam.ExecutionModeOrdinary {
			// Restore the exact pending frame, not the earlier, unmeasured canonical one.
			job.keyframe.stamp = prepared.Keyframe
			if len(prepared.HostPromptAppends) > 0 {
				job.keyframe.appends = cloneHostPromptAppends(prepared.HostPromptAppends)
			}
			job.projectGoalPrompt(&prepared)
			job.keyframe.appends = cloneHostPromptAppends(prepared.HostPromptAppends)
		}
		appendRelatedGoalPrompt(job, &prepared)
		job.policyPendingRequest = &prepared
	}
	return req, nil
}
