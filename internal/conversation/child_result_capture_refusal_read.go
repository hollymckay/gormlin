package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func childRefusalReadFailure(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := strings.SplitN(err.Error(), "\n", 2)[0]
	if i := strings.IndexAny(message, "{<"); i >= 0 {
		message = message[:i] + "[content omitted]"
	}
	message, _ = diag.RedactOperatorSummary(message)
	message = strings.TrimSpace(message)
	if len(message) > 512 {
		message = message[:512]
		for !utf8.ValidString(message) {
			message = message[:len(message)-1]
		}
	}
	if message == "" {
		message = "storage detail unavailable"
	}
	typed := seam.TypedError{Code: seam.CodeRouteUnavailable, Phase: seam.PhaseValidation, Retryability: seam.RetrySafeAfterBackoff,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction,
		Message:         "Child failure history is unavailable: " + message,
		UnderlyingCause: seam.UnderlyingCause{Source: "conversation.child_refusal", Type: "retained_failure_read", Message: message}}
	return errors.Join(typed, err)
}

func (s *Store) ReadChildResultCaptureRefusals(ctx context.Context, request seam.ChildResultCaptureRefusalRequest) (seam.ChildResultCaptureRefusalPage, error) {
	var out seam.ChildResultCaptureRefusalPage
	if s == nil || s.homes == nil ||
		!boundedIdentity(string(request.ParentConversationID), 512) || len(request.CursorEpoch) > 512 || request.AfterSequence < 0 || request.Limit < 0 || request.Limit > 100 {
		return out, admissionProtocol("capture_refusal_read_request", "The child capture refusal request is incomplete or outside its bounds.")
	}
	limit := request.Limit
	if limit == 0 {
		limit = 25
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return out, childRefusalReadFailure(err)
	}
	childJobMu.Lock()
	authority := refusalAuthorityLocked(root)
	if request.AfterSequence > 0 && request.CursorEpoch != authority.epoch {
		childJobMu.Unlock()
		return out, admissionConflict("capture_refusal_cursor_stale", "Child failure history changed sessions. Refresh from the beginning to continue.")
	}
	epoch := authority.epoch
	rows, err := s.retainedRefusals(ctx, request.ParentConversationID)
	for _, row := range rows {
		if row.Sequence > authority.high {
			authority.high = row.Sequence
		}
	}
	childJobMu.Unlock()
	if err != nil {
		failure := childRefusalReadFailure(err)
		if s.log != nil {
			var safe seam.TypedError
			if errors.As(failure, &safe) {
				s.log.Warn("child capture failure history unavailable", "module", "conversation", "cause", safe.Message, "effect", "previously displayed failures may be incomplete")
			}
		}
		return out, failure
	}
	var matched []seam.ChildResultCaptureRefusal
	for _, r := range rows {
		if r.ParentConversationID == request.ParentConversationID && r.Sequence > request.AfterSequence {
			matched = append(matched, r)
		}
	}
	out.SchemaVersion = seam.ChildResultCaptureRefusalSchema
	out.CursorEpoch = epoch
	out.Refusals = make([]seam.ChildResultCaptureRefusal, 0, min(len(matched), limit))
	if len(matched) > limit {
		out.HasMore = true
		matched = matched[:limit]
	}
	out.ThroughSequence = request.AfterSequence
	for _, refusal := range matched {
		out.Refusals = append(out.Refusals, refusal)
		out.ThroughSequence = refusal.Sequence
	}
	if raw, marshalErr := json.Marshal(out); marshalErr != nil || len(raw) > 16<<20 {
		return seam.ChildResultCaptureRefusalPage{}, admissionProtocol("capture_refusal_read_bounds", "The child capture refusal page exceeds its read bound.")
	}
	return out, nil
}
