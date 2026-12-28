package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Preparation is cancellable even though no provider dispatch has begun. Its
// dependency errors must not erase a Stop already accepted by the authority.
func (a *Authority) reconcilePreparationStop(job *dispatchJob, failure seam.TypedError) seam.TypedError {
	a.mu.Lock()
	stopped := job.op.cancelRequested && !job.op.dispatchStarted
	cause := job.op.cancellationCause
	a.mu.Unlock()
	if !stopped {
		return failure
	}
	a.logWith(job.op.operationID, job.op.traceID).Info("message: preparation stopped", "receipt", true,
		"decision_point", "cancellation", "cause", cause, "preparation_failure", failure.UnderlyingCause.Type,
		"effect", "the pre-provider turn settles as cancelled")
	failure = a.classifier.Classify(context.Background(), seam.ClassificationEvidence{
		Phase: seam.PhaseCancellation, Outcome: seam.OutcomeCancelled,
	})
	failure.UnderlyingCause = cause.underlying()
	return failure
}

// Settle each physical attempt, including summaries and restored/renewed turns,
// against the request actually passed to the adapter, never accepted provenance.
func (a *Authority) dispatchObservedModel(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, sink seam.StreamSink) (seam.DispatchOutcome, error) {
	if err := ctx.Err(); err != nil {
		if err == context.Canceled {
			return cancelledPreparationOutcome("internal/message.dispatchObservedModel")
		}
		started := false
		return seam.DispatchOutcome{Started: &started}, err
	}
	coordinate := seam.CloneRouteModelCoordinate(req.RouteModel)
	handoff := job.handoff == handoffRequested && req.Purpose == ""
	started := time.Now()
	if handoff {
		// Capture before provider acceptance clears the inbox claim.
		job.handoffBoundary = 0
		if len(job.inboxBoundaryItems) > 0 && hasClaimedBoundary(job.working, job.inboxBoundaryItems) {
			job.handoffBoundary = job.working.Revision
		}
		appendAutoHandoff(&req)
	}
	result, err := adapter.Dispatch(ctx, req, sink)
	if handoff {
		outcome := "failed"
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled) || result.TerminalEventType == seam.StreamMessageCancelled:
			outcome = "cancelled"
		case err == nil && result.Failure == nil && isHandoffCall(result):
			job.handoff = handoffSubmitted
			outcome = "submitted"
		case recoverHandoff(req.Binding, result, err):
			job.handoff = handoffRejected
			outcome = "summary_recovery"
		}
		if job.handoff != handoffSubmitted {
			result.AssistantContent = nil
			result.ToolCalls = nil
		}
		a.log.Info("message: automatic handoff generation", "module", "message", "receipt", true, "operation_id", job.op.operationID, "usage_attempt_id", job.currentUsageAttemptID, "outcome", outcome, "stop_reason", result.StopReason, "duration_ms", time.Since(started).Milliseconds())
	}
	result = a.recordUnavailableModel(ctx, job.op.operationID, coordinate, result)
	if err == nil {
		a.recordAcceptedModel(ctx, job.op.operationID, coordinate, result)
	}
	return result, err
}
