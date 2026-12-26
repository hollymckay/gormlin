package message

import (
	"errors"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// logAttemptRecord writes the message.provider_attempt event for one
// attempt with the retry classification the test supplies, so provider text can
// be put into the failure and the evidence. It returns the decoded record and
// the re-encoded JSON an operator reading the log would see.
func logAttemptRecord(t *testing.T, result seam.DispatchOutcome, failure provider.HTTPRetryFailure,
	retryable bool, err error) (map[string]any, string) {
	t.Helper()
	job := &dispatchJob{op: &opState{operationID: "op-1", traceID: "trace-1", configRevision: seam.ConfigRevisionInt(2)}}
	decision, cause := retryDecision(result, err, failure, retryable, 1, 0)
	return attemptRecord(t, job, seam.BindingCoordinate{RouteTypeID: "RT-ANTHROPIC-SUBSCRIPTION-MESSAGES"},
		result, failure, retryable, 0, 0, decision, cause, err)
}

// assertReceiptOmits fails when any field of the receipt still contains the
// provider-supplied text. The whole record is checked, not one key: the same
// value can surface under several fields, which is how this receipt leaked.
func assertReceiptOmits(t *testing.T, receiptJSON, secret string) {
	t.Helper()
	if strings.Contains(receiptJSON, secret) {
		t.Fatalf("receipt kept provider text %q: %s", secret, receiptJSON)
	}
}

// gormlin_bugs:340 round 3: cause_type, cause_reason and request_id were
// written verbatim beside the redacted cause_message. They are provider text:
// cause_type/cause_reason are copied from a host error body
// (openaicompat/failure.go:107,129) and request_id is the raw upstream
// request-id / x-request-id header (anthropic/client.go:133-146). The bounds on
// them are token-shaped, not credential-free, so each is now redacted by
// diag.RedactOperatorSummary and bounded by maxPolicyCauseBytes.
func TestAttemptReceiptRedactsProviderControlledFields(t *testing.T) {
	shapes := []struct{ name, secret string }{
		{"cookie header", "Cookie: sid=7c1f8a2b9d4e"},
		{"set-cookie header", "Set-Cookie: session=9a8b7c6d5e4f; HttpOnly"},
		{"aws access key", "AKIAIOSFODNN7EXAMPL"},
		{"github token", "ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789"},
		{"slack token", "xoxb-1234567890-abcdefghijkl"},
		{"url user-info", "https://bob:hunter2@gormlin.example/v1/turn"},
		{"curl credentials", "curl -u alice:s3cr3tpass https://example.test"},
		{"openai project key", "sk-proj-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"},
		{"anthropic key", "sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"},
	}
	typedFailure := func(cause seam.UnderlyingCause) seam.DispatchOutcome {
		return seam.DispatchOutcome{Failure: &seam.TypedError{
			Code: seam.CodeProviderRejected, Phase: seam.PhaseProvider,
			Retryability: seam.RetryNever, Fallback: seam.FallbackNever,
			Resumption: seam.ResumptionNone, Presentation: seam.PresentationOperatorAttention,
			Message: "upstream refused the request.", UnderlyingCause: cause,
		}}
	}
	for _, shape := range shapes {
		t.Run(shape.name+"/cause_type", func(t *testing.T) {
			record, receiptJSON := logAttemptRecord(t, typedFailure(seam.UnderlyingCause{
				Source: "openaicompat.http", Type: shape.secret}), provider.HTTPRetryFailure{}, false, nil)
			if _, present := record["cause_type"]; !present {
				t.Fatalf("cause_type missing; this case would pass vacuously: %s", receiptJSON)
			}
			if record["cause_type"] == shape.secret {
				t.Fatalf("cause_type is still the provider's text %q", shape.secret)
			}
			assertReceiptOmits(t, receiptJSON, shape.secret)
		})
		t.Run(shape.name+"/cause_reason", func(t *testing.T) {
			reason := "rejected_parameter:" + shape.secret
			record, receiptJSON := logAttemptRecord(t, typedFailure(seam.UnderlyingCause{
				Source: "openaicompat.http", Type: "provider_rejected", Reason: reason}),
				provider.HTTPRetryFailure{}, false, nil)
			if _, present := record["cause_reason"]; !present {
				t.Fatalf("cause_reason missing; this case would pass vacuously: %s", receiptJSON)
			}
			if record["cause_reason"] == reason {
				t.Fatalf("cause_reason is still the provider's text %q", reason)
			}
			assertReceiptOmits(t, receiptJSON, shape.secret)
		})
		t.Run(shape.name+"/cause_source", func(t *testing.T) {
			record, receiptJSON := logAttemptRecord(t, typedFailure(seam.UnderlyingCause{
				Source: shape.secret, Type: "provider_rejected"}), provider.HTTPRetryFailure{}, false, nil)
			if _, present := record["cause_source"]; !present {
				t.Fatalf("cause_source missing; this case would pass vacuously: %s", receiptJSON)
			}
			assertReceiptOmits(t, receiptJSON, shape.secret)
		})
		t.Run(shape.name+"/request_id", func(t *testing.T) {
			result := seam.DispatchOutcome{Evidence: []seam.Evidence{
				{Source: "anthropic.messages", ProviderStatus: "503", ProviderRequestID: shape.secret}}}
			record, receiptJSON := logAttemptRecord(t, result, provider.HTTPRetryFailure{}, false,
				errors.New("anthropic refused the request (HTTP 503)"))
			if _, present := record["request_id"]; !present {
				t.Fatalf("request_id missing; this case would pass vacuously: %s", receiptJSON)
			}
			if record["request_id"] == shape.secret {
				t.Fatalf("request_id is still the provider's text %q", shape.secret)
			}
			assertReceiptOmits(t, receiptJSON, shape.secret)
		})
	}
	// A retryable transport failure words both its status and its cause from the
	// same provider text.
	t.Run("transport_error status and cause", func(t *testing.T) {
		secret := "Cookie: sid=7c1f8a2b9d4e"
		failure := provider.HTTPRetryFailure{Provider: "openai", Cause: secret}
		record, receiptJSON := logAttemptRecord(t, seam.DispatchOutcome{}, failure, true, errors.New("dial failed"))
		status, _ := record["status"].(string)
		if !strings.HasPrefix(status, "transport_error:") || status == "transport_error:"+secret {
			t.Fatalf("status = %q; want a redacted transport_error status", status)
		}
		if record["cause"] == secret {
			t.Fatalf("cause is still the provider's text %q", secret)
		}
		assertReceiptOmits(t, receiptJSON, secret)
	})
}

// gormlin_bugs:340 round 4 (GPT-6.2-Sol review of 612a8aeab): the typed cause
// fields took boundPolicyCause's FULL return, so a long provider-worded
// cause_type / cause_reason / cause_source / failure code escaped the bound.
func TestAttemptReceiptBoundsTypedCauseFields(t *testing.T) {
	long := strings.Repeat("x", maxPolicyCauseBytes*4)
	result := seam.DispatchOutcome{Failure: &seam.TypedError{
		Code: seam.Code(long), Phase: seam.PhaseProvider,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationOperatorAttention,
		Message:         "upstream refused the request.",
		UnderlyingCause: seam.UnderlyingCause{Source: long, Type: long, Reason: long},
	}}
	record, receiptJSON := logAttemptRecord(t, result, provider.HTTPRetryFailure{}, false, nil)
	for _, key := range []string{"cause_source", "cause_type", "cause_reason", "cause_failure_code"} {
		value, ok := record[key].(string)
		if !ok {
			t.Fatalf("%s missing; this case would pass vacuously: %s", key, receiptJSON)
		}
		if len(value) > maxPolicyCauseBytes+len(policyCauseEllipsis) {
			t.Fatalf("%s is %d bytes; want at most the %d-byte bound plus the ellipsis", key, len(value), maxPolicyCauseBytes)
		}
	}
	if strings.Contains(receiptJSON, long) {
		t.Fatalf("receipt kept a whole %d-byte provider-worded cause field", len(long))
	}
}

// gormlin_bugs:340 round 3: an attempt can answer with a Go error and a typed
// outcome failure together (codex adapter.go:200, message/usage.go:120). The
// failure's code is the class the operator needs, and it was dropped whenever
// an error was present.
func TestAttemptReceiptRecordsFailureCodeBesideError(t *testing.T) {
	typed := seam.TypedError{
		Code: seam.CodeProtocolUnqualified, Phase: seam.PhaseProvider,
		Message:         "Codex completed the turn but Gormlin could not match a host tool request to it.",
		UnderlyingCause: seam.UnderlyingCause{Source: "provider.codex", Type: "host_mcp_intent_unjoined"},
	}
	err := errors.New("codex: provider completed with 1 MCP request(s) lacking a current-turn native intent")
	record, receiptJSON := logAttemptRecord(t, seam.DispatchOutcome{Failure: &typed}, provider.HTTPRetryFailure{}, false, err)
	if record["cause_failure_code"] != string(seam.CodeProtocolUnqualified) {
		t.Fatalf("cause_failure_code = %v; want %q beside the error: %s",
			record["cause_failure_code"], seam.CodeProtocolUnqualified, receiptJSON)
	}
	if message, _ := record["cause_message"].(string); message != err.Error() {
		t.Fatalf("cause_message = %q; want the error's own message %q", message, err.Error())
	}
}
