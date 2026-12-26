package seam

import "errors"

// CodeContextOverflow: phase provider, explicit_policy_only, user_action. A
// provider rejected a request because the conversation no longer fits one of
// the selected model's per-request limits.
const CodeContextOverflow Code = "ERR-CONTEXT-OVERFLOW"

var contextOverflowCodeDefault = CodeDefault{Code: CodeContextOverflow, Status: CodeStatusAmendmentProposal,
	Phase: PhaseProvider, Retryability: RetryExplicitPolicyOnly, Presentation: PresentationUserAction,
	Meaning: "Provider rejected the request because it exceeds the model's context window or another per-request limit."}

// ContextOverflow is the evidence that a provider rejected a request because
// it exceeds the selected model's context window (ERR-CONTEXT-OVERFLOW), or a
// per-request byte or media limit that a growing conversation reaches.
//
// Every adapter classifies its own provider's rejection shape into this one
// value; the message authority recovers by compacting once and retrying once.
// It holds closed codes and numbers only, never provider message text, so it
// is safe on receipts, logs and the operator transcript.
type ContextOverflow struct {
	// Provider is the adapter's closed name: openai, anthropic, gemini,
	// ollama or codex.
	Provider string `json:"provider"`
	// ProviderCode is the provider's own closed code when it has one
	// (context_length_exceeded, contextWindowExceeded) or the adapter's closed
	// name for the recognized message shape (prompt_too_long, ...).
	ProviderCode string `json:"provider_code"`
	// LimitKind names what the provider counted. Empty means tokens (the
	// context window); LimitTokens and RequestedTokens are set only for tokens.
	LimitKind string `json:"limit_kind,omitempty"`
	// LimitTokens is the context limit the provider stated for this request.
	// Nil means the provider did not state one; nothing is inferred.
	LimitTokens *int64 `json:"limit_tokens,omitempty"`
	// RequestedTokens is the size the provider counted for the rejected
	// request (input, plus the output reservation when the provider counts it).
	RequestedTokens *int64 `json:"requested_tokens,omitempty"`
	// LimitSource names where LimitTokens came from.
	LimitSource string `json:"limit_source,omitempty"`
}

// Limit kinds for ContextOverflow.LimitKind.
const (
	// OverflowKindRequestBytes: the request body is over the provider's byte
	// limit (Anthropic 413 request_too_large, Gemini payload size).
	OverflowKindRequestBytes = "request_bytes"
	// OverflowKindMediaCount: the request carries more images or document
	// pages than the provider accepts in one request.
	OverflowKindMediaCount = "media_count"
	// OverflowKindImageSize: an image is over the pixel size the provider
	// accepts in a request with many images. Shorter text does not help.
	OverflowKindImageSize = "image_size"
)

// Limit sources for ContextOverflow.LimitSource.
const (
	// OverflowLimitFromError: the number is in the provider's error response.
	OverflowLimitFromError = "provider_error"
	// OverflowLimitFromLoadedModel: the provider's own report of the context
	// the loaded model is running with (Ollama /api/ps context_length).
	OverflowLimitFromLoadedModel = "provider_loaded_model"
)

// ReplyStoppedAtContextWindow is the closed Evidence.ProviderErrorCode an
// adapter sets on a completed outcome whose reply the provider stopped
// because input plus output reached the context window (Anthropic
// stop_reason model_context_window_exceeded; Ollama done_reason length before
// num_predict). The outcome's StopReason is max_tokens, so no cut-off tool
// call runs; the message authority shows the operator that the reply is cut.
const ReplyStoppedAtContextWindow = "reply_stopped_at_context_window"

// ReplyStoppedAtContextWindowOf reports whether outcome carries that marker.
func ReplyStoppedAtContextWindowOf(outcome DispatchOutcome) bool {
	if outcome.StopReason != StopReasonMaxTokens {
		return false
	}
	for _, ev := range outcome.Evidence {
		if ev.ProviderErrorCode == ReplyStoppedAtContextWindow {
			return true
		}
	}
	return false
}

// NewContextOverflowError builds the one typed error every adapter returns
// for a classified overflow. message must be Gormlin-authored text.
func NewContextOverflowError(source string, overflow ContextOverflow, message string) TypedError {
	o := overflow
	return TypedError{Code: CodeContextOverflow, Phase: PhaseProvider,
		Retryability: RetryExplicitPolicyOnly, Fallback: FallbackNever,
		Resumption: ResumptionManual, Presentation: PresentationUserAction, Message: message,
		UnderlyingCause: UnderlyingCause{Source: source, Type: "context_overflow",
			Reason: overflow.ProviderCode, ContextOverflow: &o}}
}

// ContextOverflowOf reports the classified overflow carried by a dispatch
// outcome's failure or anywhere in its error chain. It is the typed accessor
// for the provider-stated limit (LimitTokens/LimitSource).
func ContextOverflowOf(failure *TypedError, err error) (ContextOverflow, bool) {
	if failure != nil && failure.Code == CodeContextOverflow {
		return overflowEvidence(*failure), true
	}
	var typed TypedError
	if errors.As(err, &typed) && typed.Code == CodeContextOverflow {
		return overflowEvidence(typed), true
	}
	var pointer *TypedError
	if errors.As(err, &pointer) && pointer != nil && pointer.Code == CodeContextOverflow {
		return overflowEvidence(*pointer), true
	}
	return ContextOverflow{}, false
}

func overflowEvidence(typed TypedError) ContextOverflow {
	if typed.UnderlyingCause.ContextOverflow == nil {
		return ContextOverflow{ProviderCode: typed.UnderlyingCause.Reason}
	}
	return *typed.UnderlyingCause.ContextOverflow
}
