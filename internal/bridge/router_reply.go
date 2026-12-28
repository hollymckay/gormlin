package bridge

import (
	"errors"
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/lanui"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/subscriptioncomparison"
)

// replyError posts a typed gormlin.bridge.error.v1 for env's correlation id. The
// cause_type of the 2026-09-21 wire-contract amendment is derived from code
// alone here: a caller that reached this overload has no typed host error left to
// read. Where code alone cannot say which refusal happened, the field is omitted
// and the consumer falls back to code.
func (r *Router) replyError(env Envelope, code seam.Code, msg string, log *slog.Logger) {
	r.replyErrorCause(env, code, msg, refusalForCode(code), log)
}

// replyTypedError is the classified path: it prefers the refusal the host's own
// typed error carries, because that producer owns the mapping from its typed
// refusal vocabulary into the closed wire set. It falls back to the code table
// and then to an omitted field. Route handlers that hold the error should call
// this instead of replyError so a refusal reaches the page as glyph+word.
func (r *Router) replyTypedError(env Envelope, err error, fallback seam.Code, msg string, log *slog.Logger) {
	var unwired unwiredRouteOwner
	if errors.As(err, &unwired) {
		r.replyUnwired(env, string(unwired), log)
		return
	}
	code := typedCode(err, fallback)
	cause := typedRefusal(err)
	if cause == seam.RefusalUnclassified {
		cause = refusalForCode(code)
	}
	detail := typedCauseDetail(err)
	if env.SchemaVersion == SchemaPalaceCitationsQuery {
		if value, ok := typedErrorValue(err); ok && value.UnderlyingCause.Source == "internal/palace" &&
			isCitationCursorRefusal(value.Code, value.UnderlyingCause.Type) {
			detail = value.UnderlyingCause.Type
		}
	}
	r.replyErrorCauseDetail(env, code, msg, cause, detail, log)
}

// replyErrorCause is the single shaping point for a bridge error reply. cause is
// a classification only: seam drops anything unregistered, and the log carries
// the same value so a refusal is diagnosable without reading the page. A
// refusal the host gives a well-formed request in the current state is an Info
// receipt; every other cause, unclassified included, is a fault and a warning.
func (r *Router) replyErrorCause(env Envelope, code seam.Code, msg string, cause seam.RefusalCause, log *slog.Logger) {
	r.replyErrorCauseDetail(env, code, msg, cause, "", log)
}

// replyErrorCauseDetail is replyErrorCause plus detail, the producer's typed
// cause for a code that covers several states. detail is already validated and
// bounded by its producer; an empty one is omitted from both the log and wire.
func (r *Router) replyErrorCauseDetail(env Envelope, code seam.Code, msg string, cause seam.RefusalCause, detail string, log *slog.Logger) {
	wire := cause.Wire()
	attrs := refusalReplyAttrs(env, code, msg, cause, detail)
	if stateRefusals[wire] || (env.SchemaVersion == SchemaPalaceCitationsQuery && isCitationCursorRefusal(code, detail)) {
		log.Info("bridge: reply refusal", append(attrs, "receipt", true)...)
	} else {
		log.Warn("bridge: reply error", attrs...)
	}
	kind, payload := ErrorReplyCauseDetail(env.CorrelationID, code, msg, wire, detail, env)
	r.post(kind, payload, env.CorrelationID)
}

// The page can recover from either refusal by dropping the cursor. Only
// these exact producer codes and details have that meaning.
func isCitationCursorRefusal(code seam.Code, detail string) bool {
	return (code == seam.CodeProtocolUnqualified && detail == "citation_cursor_invalid") ||
		(code == seam.CodeGenerationStale && detail == "citation_cursor_stale")
}

// replyHostShutdownCancellation carries the lane admission decision to the
// page as a typed lifecycle cause and keeps the shutdown record at DEBUG.
func (r *Router) replyHostShutdownCancellation(env Envelope, log *slog.Logger) {
	log.Debug("bridge: request cancelled by host shutdown", "module", string(seam.ModuleBridge),
		"code", seam.CodeCancelled, "cause", seam.HostShutdownCauseType, "correlation_id", env.CorrelationID,
		"kind_seen", string(env.Kind), "schema_version_seen", env.SchemaVersion, "receipt", true)
	kind, payload := ErrorReplyCauseDetail(env.CorrelationID, seam.CodeCancelled, "The application is closing.",
		seam.RefusalUnclassified, seam.HostShutdownCauseType, env)
	r.post(kind, payload, env.CorrelationID)
}

// refusalReplyAttrs is the one receipt shape for a bridge error reply. The
// classification and, when the producer gave one, the typed cause detail travel
// together so a refusal is diagnosable from the log alone.
func refusalReplyAttrs(env Envelope, code seam.Code, msg string, cause seam.RefusalCause, detail string) []any {
	wire := cause.Wire()
	attrs := []any{"module", string(seam.ModuleBridge), "schema", SchemaBridgeError,
		"code", string(code), "cause_type", string(wire), "correlation_id", env.CorrelationID,
		"kind_seen", string(env.Kind), "schema_version_seen", env.SchemaVersion, "message", msg}
	if detail != "" {
		attrs = append(attrs, "cause_detail", detail)
	}
	return attrs
}

// typedRefusal reads the refusal a host typed error already classified, whether
// it arrives as a value, a pointer, or wrapped.
func typedRefusal(err error) seam.RefusalCause {
	value, ok := typedErrorValue(err)
	if !ok {
		return seam.RefusalUnclassified
	}
	return value.CauseType.Wire()
}

// typedErrorValue reads a host typed error, whether it arrives as a value, a
// pointer, or wrapped.
func typedErrorValue(err error) (seam.TypedError, bool) {
	if err == nil {
		return seam.TypedError{}, false
	}
	var value seam.TypedError
	if errors.As(err, &value) {
		return value, true
	}
	var pointer *seam.TypedError
	if errors.As(err, &pointer) && pointer != nil {
		return *pointer, true
	}
	return seam.TypedError{}, false
}

// typedCauseDetail is the producer's typed cause for a refusal whose code covers
// several states. A refused operator charge carries its durability outcome
// (charge_not_saved or charge_uncertain) so the page never parses the sentence.
// ERR-ORPHAN-HELD is the owner-recovery family's single code, so
// its reply and receipt carry the conversation journal's exact hold cause
// (dispatch_missing, dispatch_not_active_at_head, native_candidate_required,
// attachment_target_mismatch, competing_dispatch, accepted_coordinate_invalid,
// and the release-path causes). A value that is not [a-z][a-z0-9_]{0,63} is
// omitted rather than put on the wire.
func typedCauseDetail(err error) string {
	if outcome := subscriptioncomparison.Outcome(err); outcome != "" {
		return outcome
	}
	value, ok := typedErrorValue(err)
	if !ok {
		return ""
	}
	if value.Code == seam.CodeJobConflict && value.UnderlyingCause.Source == "internal/jobs" {
		switch value.UnderlyingCause.Type {
		case "parent_work_ended", "parent_conversation_gone", "parent_status_unreadable", "manual_inbox_unavailable", "resolution_in_progress":
			return value.UnderlyingCause.Type
		}
		return ""
	}
	if value.Code != seam.CodeOrphanHeld {
		return ""
	}
	cause := value.UnderlyingCause.Type
	return qualifiedHoldCause(cause)
}

func qualifiedHoldCause(cause string) string {
	if cause == "" || len(cause) > 64 || cause[0] < 'a' || cause[0] > 'z' {
		return ""
	}
	for _, r := range cause[1:] {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return cause
}

// replyRejection turns a lane rejection into a typed bridge.error reply,
// logging the Q3 fields (lane, bound, observed depth) on every rejection.
func (r *Router) replyRejection(env Envelope, rej *seam.Rejection, log *slog.Logger) {
	code := seam.CodeProtocolUnqualified
	msg := "admission rejected"
	cause := seam.RefusalUnclassified
	if rej != nil {
		code = seam.Code(rej.Code)
		msg = string(rej.Code)
		if rej.Code == seam.RejectQueueFull {
			code, msg, cause = seam.CodeAdmissionQueueFull, "legacy queue capacity rejection", seam.RefusalQueueFull
		}
		if rej.Error != nil {
			code = rej.Error.Code
			if rej.Error.Message != "" {
				msg = rej.Error.Message
			}
			if classified := rej.Error.CauseType.Wire(); classified != seam.RefusalUnclassified {
				cause = classified
			} else if mapped := refusalForCode(code); mapped != seam.RefusalUnclassified {
				cause = mapped
			}
		}
		log.Warn("bridge: lane rejection", "lane", rej.Lane, "code", rej.Code,
			"bound", rej.Bound, "observed_depth", rej.ObservedDepth, "schema_version", env.SchemaVersion)
	}
	r.replyErrorCause(env, code, msg, cause, log)
}

// pageClosedCause names a post failure that is the page's own lifecycle, or "".
func pageClosedCause(err error) string {
	switch {
	case errors.Is(err, io.ErrClosedPipe):
		return "io.ErrClosedPipe"
	case errors.Is(err, lanui.ErrPageChannelClosed):
		return "lanui.ErrPageChannelClosed"
	}
	return ""
}

// post posts one outbound message and logs a post failure rather than
// propagating it: page delivery is best-effort, not a data-safety operation.
func (r *Router) post(kind string, payload any, corr string) {
	r.keepAnswer(kind, payload, corr)
	if err := r.postTo(kind, payload, corr); err != nil {
		// A page that closed or reconnected (including the LAN UI page channel) is a normal page lifecycle.
		if closed := pageClosedCause(err); closed != "" {
			r.log.Debug("bridge.page_closed", "module", string(seam.ModuleBridge),
				"op_id", corr, "decision", "page_closed", "cause", closed,
				"correlation_id", corr, "kind", kind)
			return
		}
		r.log.Error("bridge: post failed", "module", string(seam.ModuleBridge),
			"correlation_id", corr, "kind", kind, "error", err.Error())
	}
}

// logRefusalContext logs a route's own context for a refusal at the same
// classification replyErrorCause uses: a receipt when the host refused a
// well-formed request because of the current state, a warning for a fault.
func logRefusalContext(log *slog.Logger, msg string, err error, fallback seam.Code, attrs ...any) {
	cause := typedRefusal(err)
	if cause == seam.RefusalUnclassified {
		cause = refusalForCode(typedCode(err, fallback))
	}
	if stateRefusals[cause] {
		log.Info(msg, append(attrs, "receipt", true)...)
		return
	}
	log.Warn(msg, attrs...)
}

// postTo posts through the page channel. A polling read's reply names the poll
// debug module as a declared argument, so the channel logs its dispatch there.
func (r *Router) postTo(kind string, payload any, corr string) error {
	module := seam.ModuleBrowser
	if lanes := r.lanesNow(); lanes != nil && lanes.IsPoll(corr) {
		module = seam.ModulePoll
	}
	return r.ch.PostToPage(module, kind, payload)
}
