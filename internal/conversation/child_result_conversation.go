package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A later child conversation turn has its own accepted operation and result.
// It is a supplemental source, never a second invocation for the work origin.
func resolveConversationResult(ctx context.Context, producer *WorkProducer, out *seam.ChildResultObservation) error {
	original, err := readWorkInvocation(ctx, out.ChildWorkOriginID)
	if err != nil {
		return err
	}
	accepted, _, err := readAcceptedDispatch(ctx, out.Source.OperationID)
	if err != nil {
		return err
	}
	result, err := readAcceptedOperationResult(ctx, accepted, 0, producer.store.transcriptFiles)
	if err != nil {
		return err
	}
	if result == nil {
		return conversationMissing("child_conversation_result_missing")
	}
	// InvocationID stays absent: Source names the real later operation and
	// OriginalOperationID preserves lineage to the one immutable work invocation.
	out.OriginalOperationID = original.Invocation.Accepted.OperationID
	out.Outcome, out.Response, out.Error = result.Outcome, result.Response, result.Error
	interruptIfHostShutdown(out)
	if err = setChildFinalReport(out, result); err != nil {
		return err
	}
	out.SourceObservedAt = result.CreatedAt
	if out.SourceObservedAt.IsZero() || !validChildOutcome(out.Outcome) {
		return admissionProtocol("child_conversation_outcome", "The supplemental child result outcome is incomplete.")
	}
	return nil
}
