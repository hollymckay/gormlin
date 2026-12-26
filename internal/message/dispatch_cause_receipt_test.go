package message

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// logAttempt writes the message.provider_attempt event for one attempt with
// the fields the retry loop records, and returns the decoded record.
func logAttempt(t *testing.T, result seam.DispatchOutcome, err error) map[string]any {
	t.Helper()
	job := &dispatchJob{op: &opState{operationID: "op-1", traceID: "trace-1", configRevision: seam.ConfigRevisionInt(2)}}
	decision, cause := retryDecision(result, err, provider.HTTPRetryFailure{}, false, 1, 0)
	record, _ := attemptRecord(t, job, seam.BindingCoordinate{RouteTypeID: "RT-OPENAI-SUBSCRIPTION-APPSERVER"},
		result, provider.HTTPRetryFailure{}, false, 0, 0, decision, cause, err)
	return record
}

// logTerminalAttempt is logAttempt for a terminal attempt with no typed
// outcome failure.
func logTerminalAttempt(t *testing.T, err error) map[string]any {
	t.Helper()
	return logAttempt(t, seam.DispatchOutcome{}, err)
}

// gormlin_bugs:340: the receipt named only the error type ("*fmt.wrapError"),
// so the reason the turn ended was lost. The wrapped message is now recorded
// beside the type name the receipt already carried.
func TestTerminalAttemptLogsWrappedCauseMessage(t *testing.T) {
	inner := errors.New("codex: provider completed with 1 MCP request(s) lacking a current-turn native intent")
	err := fmt.Errorf("codex: host_mcp_intent_unjoined: %w", inner)
	record := logTerminalAttempt(t, err)
	if record["decision"] != "terminal" || record["cause"] != "*fmt.wrapError" {
		t.Fatalf("decision=%v cause=%v; want the unchanged terminal type name", record["decision"], record["cause"])
	}
	message, _ := record["cause_message"].(string)
	if message != err.Error() {
		t.Fatalf("cause_message = %q; want the whole error message %q", message, err.Error())
	}
	if !strings.Contains(message, "host_mcp_intent_unjoined") || !strings.Contains(message, "lacking a current-turn native intent") {
		t.Fatalf("cause_message = %q; want the wrapped reason", message)
	}
	if record["cause_message_bytes"] != float64(len(err.Error())) || record["cause_message_truncated"] != false {
		t.Fatalf("bytes=%v truncated=%v; want %d and false", record["cause_message_bytes"], record["cause_message_truncated"], len(err.Error()))
	}
	if _, extra := record["cause_type"]; extra {
		t.Fatalf("cause_type = %v; want none for an untyped wrap", record["cause_type"])
	}
}

// gormlin_bugs:340 review, defect 1: diag.RedactText is the tool-output
// redactor and leaves cookie headers, provider token prefixes, URL user-info
// and credential flags intact. This receipt faces operators, so it must use
// the stricter operator-summary redactor the sibling receipts already use.
func TestTerminalAttemptRedactsOperatorSummarySecrets(t *testing.T) {
	cases := []struct {
		name   string
		secret string
		text   string
	}{
		{"cookie header", "sid=7c1f8a2b9d4e", "upstream refused: Cookie: sid=7c1f8a2b9d4e; path=/"},
		{"set-cookie header", "session=9a8b7c6d5e4f", "upstream refused: Set-Cookie: session=9a8b7c6d5e4f; HttpOnly"},
		{"aws access key", "AKIAIOSFODNN7EXAMPL", "signing failed for AKIAIOSFODNN7EXAMPL"},
		{"github token", "ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789", "push refused with ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789"},
		{"slack token", "xoxb-1234567890-abcdefghijkl", "slack said invalid_auth for xoxb-1234567890-abcdefghijkl"},
		{"url user-info", "hunter2", "dial failed: Post https://bob:hunter2@gormlin.example/v1/turn: EOF"},
		{"curl credentials", "alice:s3cr3tpass", "proxy probe ran curl -u alice:s3cr3tpass https://example.test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record := logTerminalAttempt(t, errors.New(tc.text))
			message, ok := record["cause_message"].(string)
			if !ok {
				t.Fatalf("cause_message missing for %q", tc.text)
			}
			if strings.Contains(message, tc.secret) {
				t.Fatalf("cause_message kept %q: %q", tc.secret, message)
			}
			if !strings.Contains(message, "<redacted>") {
				t.Fatalf("cause_message = %q; want the repo's redaction marker", message)
			}
		})
	}
}

// codexTurnFailure stands in for internal/provider/codex.TurnFailure: the
// adapter's typed error carries its own classified cause, and the receipt must
// record it instead of leaving "*fmt.wrapError" as the whole story.
type codexTurnFailure struct {
	reason  string
	message string
}

func (e *codexTurnFailure) Error() string { return "codex: remote turn failed: " + e.reason }

func (e *codexTurnFailure) DispatchCause() seam.UnderlyingCause {
	return seam.UnderlyingCause{Source: "provider.codex", Type: "turn_failed", Reason: e.reason, Message: e.message}
}

// gormlin_bugs:340 review, defect 2: a wrap hides the adapter's typed cause, so
// the receipt logged "*fmt.wrapError" and nothing else. It now walks the chain
// for DispatchCause, the interface the authority already classifies with.
func TestTerminalAttemptRecordsDispatchCause(t *testing.T) {
	failure := &codexTurnFailure{reason: "usage_limit_reached", message: "Your usage limit will reset at 3:00 PM."}
	err := fmt.Errorf("codex: await turn: %w", failure)
	record := logTerminalAttempt(t, err)
	if record["cause"] != "*fmt.wrapError" {
		t.Fatalf("cause=%v; want the unchanged type name", record["cause"])
	}
	if record["cause_type"] != "turn_failed" || record["cause_reason"] != "usage_limit_reached" || record["cause_source"] != "provider.codex" {
		t.Fatalf("cause_type=%v cause_reason=%v cause_source=%v; want the adapter's classified cause",
			record["cause_type"], record["cause_reason"], record["cause_source"])
	}
	if message, _ := record["cause_message"].(string); message != err.Error() {
		t.Fatalf("cause_message = %q; want the error's own message %q", message, err.Error())
	}
}

// gormlin_bugs:340 review, defect 3: a terminal attempt can carry a typed
// outcome failure with no Go error at all (Codex's standing-instruction
// validation). The receipt said cause=provider_terminal_without_error and
// dropped the failing code, its underlying cause and its message.
func TestTerminalAttemptRecordsTypedFailureWithoutError(t *testing.T) {
	typed := seam.TypedError{
		Code: seam.CodeProtocolUnqualified, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionNone, Presentation: seam.PresentationPolicyHold,
		Message: "Native standing-agent instruction attribution is invalid.",
		UnderlyingCause: seam.UnderlyingCause{Source: "provider.codex", Type: "standing_instruction_attribution_invalid",
			Reason: "attribution_mismatch", Message: "Native standing-agent instruction attribution is invalid."},
	}
	record := logAttempt(t, seam.DispatchOutcome{Failure: &typed}, nil)
	if record["cause"] != "provider_terminal_without_error" {
		t.Fatalf("cause=%v; want the unchanged terminal classification", record["cause"])
	}
	if record["cause_failure_code"] != string(seam.CodeProtocolUnqualified) {
		t.Fatalf("cause_failure_code=%v; want %q", record["cause_failure_code"], seam.CodeProtocolUnqualified)
	}
	if record["cause_type"] != "standing_instruction_attribution_invalid" || record["cause_source"] != "provider.codex" ||
		record["cause_reason"] != "attribution_mismatch" {
		t.Fatalf("cause_type=%v cause_source=%v cause_reason=%v; want the typed failure's underlying cause",
			record["cause_type"], record["cause_source"], record["cause_reason"])
	}
	if message, _ := record["cause_message"].(string); message != "Native standing-agent instruction attribution is invalid." {
		t.Fatalf("cause_message = %q; want the typed failure's message", message)
	}
	if record["cause_message_truncated"] != false {
		t.Fatalf("cause_message_truncated=%v; want false", record["cause_message_truncated"])
	}
}
