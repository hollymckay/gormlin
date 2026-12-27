package message

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/contextplan"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// contextOverflowRecovery is one compact-and-retry for one provider request.
// It is set only while the retry's preparation and dispatch run, so the
// existing preparation path (context_compaction.go) can size the summary to
// the provider's limit and report the checkpoint it saved.
type contextOverflowRecovery struct {
	overflow        seam.ContextOverflow
	rejected        rejectedRequest
	targetWindow    int64
	targetSource    string
	replyAllowance  int64
	checkpointID    seam.OpaqueID
	prepared        *overflowPreparation
	estimatedBefore int64
	estimatedAfter  int64
	failure         string
	notice          noticeReceipt
}

// The completed compaction belongs to this recovery, including any reprepare
// before its retry can send. Retain the exact checkpoint and fit budget it used.
type overflowPreparation struct {
	checkpoint seam.ContextCheckpoint
	budget     seam.DispatchContextBudget
	fitLimit   int64
	toolTokens int64
	keyframe   string
}

func (a *Authority) reprojectOverflowCheckpoint(ctx context.Context, job *dispatchJob, req seam.DispatchRequest,
	budgeted **seam.DispatchContextBudget, saved *overflowPreparation) (seam.DispatchRequest, error) {
	if err := a.ensureHistoryFloor(ctx, job, &req, &saved.checkpoint, "applied_summary_does_not_cover_floor"); err != nil {
		return req, prepStep(prepStepProjectContext, err)
	}
	projected, err := contextplan.Project(req, &saved.checkpoint)
	if err != nil {
		return req, prepStep(prepStepProjectCheckpoint, err)
	}
	projected.Keyframe = saved.keyframe
	job.projectGoalPrompt(&projected)
	appendCompletedContextCheckpoint(job, &projected, saved.checkpoint)
	budget := saved.budget
	*budgeted = &budget
	estimate := contextplan.Estimate(projected) + saved.toolTokens
	a.logWith(job.op.operationID, job.op.traceID).Info("message: overflow checkpoint reprojected", "receipt", true,
		"conversation_id", job.cmd.ConversationID, "checkpoint_id", saved.checkpoint.ID, "window_tokens", budget.WindowTokens,
		"estimated_input_tokens", estimate, "fit_limit_tokens", saved.fitLimit, "fits", estimate <= saved.fitLimit)
	if estimate > saved.fitLimit {
		return req, contextStillTooLarge{estimated: estimate, budget: saved.fitLimit, window: budget.WindowTokens, route: req.Binding.RouteTypeID}
	}
	job.preparedEstimate = estimate
	a.logPreparedContext(job, req, projected, &saved.checkpoint, "dispatch")
	return projected, nil
}

// overflowGuardSink records whether the attempt produced visible output. A
// rejection after output began is not replayed: the retry would repeat it.
type overflowGuardSink struct {
	down   seam.StreamSink
	output bool
}

func (s *overflowGuardSink) Emit(ev seam.StreamEvent) error {
	switch ev.EventType {
	case seam.StreamContentDelta, seam.StreamReasoningDelta, seam.StreamToolStarted,
		seam.StreamToolProgress, seam.StreamToolCompleted:
		if ev.ToolEvent == nil || !ev.ToolEvent.Status {
			s.output = true
		}
	}
	return s.down.Emit(ev)
}

// dispatchWithOverflowRecovery is one provider request of the conversation
// operation. On a classified context overflow it runs the existing summary
// compaction below the provider's limit and retries the request once; a reply
// the provider cut at the context window is named on screen.
func (a *Authority) dispatchWithOverflowRecovery(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, wrapped *sequencedSink) (seam.DispatchOutcome, error) {
	outcome, err := a.dispatchRecoveringOverflow(ctx, job, adapter, req, wrapped)
	a.noteReplyStoppedAtContextWindow(ctx, job, req, outcome)
	a.noteHostToolsWithheld(ctx, job, req, outcome)
	return outcome, err
}

// dispatchRecoveringOverflow never retries a retry: a second overflow is a
// named, visible failure.
func (a *Authority) dispatchRecoveringOverflow(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, wrapped *sequencedSink) (seam.DispatchOutcome, error) {
	guard := &overflowGuardSink{down: wrapped}
	job.rejectedSummary = nil
	first, firstErr := a.dispatchWithHTTPRetry(ctx, job, adapter, req, guard, wrapped)
	first, firstErr = a.redispatchForNativeThreadSeed(ctx, job, adapter, req, guard, wrapped, first, firstErr)
	first, guard, firstErr = a.recoverImageRejection(ctx, job, adapter, req, wrapped, guard, first, firstErr)
	first, guard, firstErr = a.recoverImageReplayRejection(ctx, job, adapter, req, wrapped, guard, first, firstErr)
	first, guard, firstErr = a.recoverImageSizeRejection(ctx, job, adapter, req, wrapped, guard, first, firstErr)
	overflow, overflowed := seam.ContextOverflowOf(first.Failure, firstErr)
	if !overflowed || overflow.LimitKind == seam.OverflowKindImageSize || job.policySuspended || ctx.Err() != nil {
		return first, firstErr
	}
	recovery := &contextOverflowRecovery{overflow: overflow, rejected: overflowRejection(job)}
	if reason := a.overflowRecoveryRefusal(job, req, guard); reason != "" {
		a.logContextOverflow(job, req, recovery, "not_attempted", reason)
		return overflowNotRecovered(first, firstErr, recovery, req, reason)
	}
	recovery.targetWindow, recovery.targetSource = overflowTargetWindow(overflow, recovery.rejected.estimate)
	a.logContextOverflow(job, req, recovery, "compact_and_retry", "")
	job.contextOverflow = recovery
	retry, retryErr := a.dispatchWithHTTPRetry(ctx, job, adapter, req, wrapped, wrapped)
	job.contextOverflow = nil
	return a.finishContextOverflowRecovery(ctx, job, req, recovery, first, firstErr, retry, retryErr)
}

// overflowRecoveryRefusal names why a classified overflow is not compacted
// and retried here; "" means recovery proceeds.
func (a *Authority) overflowRecoveryRefusal(job *dispatchJob, req seam.DispatchRequest, guard *overflowGuardSink) string {
	_, checkpoints := a.store.(seam.ContextCheckpointStore)
	switch {
	case req.Binding.ExecutionMode != seam.ExecutionModeOrdinary:
		return "provider_native_compaction"
	case req.Purpose != "":
		return "preparation_request"
	case guard.output:
		return "output_already_streamed"
	case !checkpoints || a.usageStore == nil || !job.provider.hasMetadata:
		return "compaction_unavailable"
	}
	return ""
}

// finishContextOverflowRecovery reports how the one recovery ended. Whenever
// a checkpoint was saved the conversation is summarized for every later
// request, so the operator is told even when the retry itself did not finish.
func (a *Authority) finishContextOverflowRecovery(ctx context.Context, job *dispatchJob, req seam.DispatchRequest,
	recovery *contextOverflowRecovery, first seam.DispatchOutcome, firstErr error,
	retry seam.DispatchOutcome, retryErr error) (seam.DispatchOutcome, error) {
	retryAttempt := job.currentUsageAttemptID
	compacted := recovery.checkpointID != ""
	switch {
	case ctx.Err() != nil || job.policySuspended:
		code, outcome := noticeRetryStopped, "cancelled"
		if ctx.Err() == nil {
			code, outcome = noticeRetryPaused, "suspended"
		}
		if !compacted {
			// Stopped or paused while compacting: no checkpoint, no retry.
			a.logContextOverflowFinished(job, recovery, outcome, "not_sent", "", retryErr)
			return retry, retryErr
		}
		a.recordContextOverflowNotice(ctx, job, recovery, code, "")
		a.logContextOverflowFinished(job, recovery, "compacted", outcome, retryAttempt, retryErr)
		return retry, retryErr
	case !compacted:
		if recovery.failure == "" {
			recovery.failure = "failed"
		}
		typed := overflowCompactionFailed(recovery, first, req)
		first.Failure = &typed
		a.logContextOverflowFinished(job, recovery, "failed", "not_sent", "", retryErr)
		return first, errors.Join(typed, firstErr)
	}
	if again, rejectedAgain := seam.ContextOverflowOf(retry.Failure, retryErr); rejectedAgain {
		// The typed failure itself says the conversation was compacted.
		typed := overflowRetryRejected(recovery, again, retry, req)
		retry.Failure = &typed
		a.logContextOverflowFinished(job, recovery, "compacted", "rejected_again", retryAttempt, retryErr)
		return retry, errors.Join(typed, retryErr)
	}
	code, outcome, cause := noticeCompactedToFit, "completed", ""
	if retryErr != nil || retry.TerminalEventType != seam.StreamMessageCompleted {
		code, outcome, cause = noticeRetryFailed, "failed", retryFailureCode(retry, retryErr)
	}
	a.recordContextOverflowNotice(ctx, job, recovery, code, cause)
	a.logContextOverflowFinished(job, recovery, "compacted", outcome, retryAttempt, retryErr)
	return retry, retryErr
}

// retryFailureCode is the closed code of a retry that failed for a reason
// other than another overflow.
func retryFailureCode(retry seam.DispatchOutcome, err error) string {
	if retry.Failure != nil && retry.Failure.Code != "" {
		return string(retry.Failure.Code)
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code != "" {
		return string(typed.Code)
	}
	return "unclassified"
}
