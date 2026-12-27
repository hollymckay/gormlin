package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// recoverImageSizeRejection sends a request once more, without its large
// earlier images, when the provider refused it for their pixel size. Compaction
// does not help here: it shortens the text and sends the newest images again.
// A request refused again keeps the provider's named refusal.
func (a *Authority) recoverImageSizeRejection(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, wrapped *sequencedSink, guard *overflowGuardSink,
	first seam.DispatchOutcome, firstErr error) (seam.DispatchOutcome, *overflowGuardSink, error) {
	overflow, ok := seam.ContextOverflowOf(first.Failure, firstErr)
	if !ok || overflow.LimitKind != seam.OverflowKindImageSize {
		return first, guard, firstErr
	}
	log := a.logWith(job.op.operationID, job.op.traceID).With("decision_point", "image_size_rejection_recovery",
		"conversation_id", job.cmd.ConversationID, "model", req.Binding.VendorModelID, "provider_code", overflow.ProviderCode,
		"rejected_usage_attempt_id", job.currentUsageAttemptID)
	if reason := imageSizeRetryRefusal(ctx, job, req, guard, imageDeliveryFor(adapter, req).manyImages); reason != "" {
		log.Warn("message: provider refused the size of images", "recovery", "not_attempted", "not_attempted_reason", reason,
			"effect", "the turn ends with the provider's refusal")
		return first, guard, firstErr
	}
	log.Info("message: provider refused the size of images", "receipt", true, "recovery", "retry_without_large_images",
		"effect", "the request is sent again without its large earlier images")
	job.largeImagesRefused = true
	retryGuard := &overflowGuardSink{down: wrapped}
	retry, retryErr := a.dispatchWithHTTPRetry(ctx, job, adapter, req, retryGuard, wrapped)
	result, causeType := "completed", ""
	switch {
	case ctx.Err() != nil:
		result = "cancelled"
	case retryErr != nil || retry.TerminalEventType != seam.StreamMessageCompleted:
		result, causeType = "failed", retryFailureCode(retry, retryErr)
	}
	log.Log(ctx, warnWhen(result == "failed"), "message: image size recovery finished", "receipt", true, "retry_outcome", result,
		"effect", "retry "+result+" after the provider refused the size of images",
		"retry_usage_attempt_id", job.currentUsageAttemptID, "retry_cause_type", causeType)
	return retry, retryGuard, retryErr
}

// imageSizeRetryRefusal names why the request is not sent again; "" means it is.
func imageSizeRetryRefusal(ctx context.Context, job *dispatchJob, req seam.DispatchRequest, guard *overflowGuardSink, limit int) string {
	switch {
	case job.largeImagesRefused:
		return "already_retried"
	case ctx.Err() != nil:
		return "cancelled"
	case job.policySuspended:
		return "policy_suspended"
	case req.Purpose != "":
		return "preparation_request"
	case guard.output:
		return "output_already_streamed"
	}
	if images, err := newestAdmittedImages(ctx, req); err == nil && limit > 0 && images > limit {
		return "newest_message_has_the_images"
	}
	return ""
}
