package message

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// The refusal cause is bounded so a multi-KB dependency error cannot become a
// multi-KB chat row (gormlin_bugs:291). The full redacted text still reaches
// the WARN receipt through policyCauseReceipt.
func TestPolicyUnavailableBoundsCause(t *testing.T) {
	long := strings.Repeat("a", 499) + "é" + strings.Repeat("b", 200)
	typed := policyUnavailable("admission_config", "Could not read live configuration snapshot for conversation chat", errors.New(long))
	cause, causeBytes, truncated := policyCauseReceipt(errors.New(long))
	if !truncated || causeBytes != len(long) || cause != long {
		t.Fatalf("receipt cause_bytes=%d truncated=%t cause=%q; want full %d bytes, truncated", causeBytes, truncated, cause, len(long))
	}
	// Byte 500 falls inside é (0xC3 0xA9), so the cut backs up to byte 499.
	want := strings.Repeat("a", 499) + policyCauseEllipsis
	if !strings.Contains(typed.Message, want) || !utf8.ValidString(typed.Message) {
		t.Fatalf("Message cause = %q; want cut on the rune boundary at %q", typed.Message, want)
	}
	if len(typed.UnderlyingCause.Message) > len("Could not read live configuration snapshot for conversation chat")+2+maxPolicyCauseBytes+len(policyCauseEllipsis) {
		t.Fatalf("bounded cause = %d bytes; want at most %d plus marker", len(typed.UnderlyingCause.Message), maxPolicyCauseBytes)
	}
	if strings.Contains(typed.Message, strings.Repeat("b", 200)) {
		t.Fatalf("Message kept the text past the cut: %q", typed.Message)
	}

	short := errors.New("injected reader failure")
	shortTyped := policyUnavailable("general_settings", "Could not read general settings snapshot for conversation chat", short)
	cause, causeBytes, truncated = policyCauseReceipt(short)
	if truncated || cause != short.Error() || causeBytes != len(short.Error()) {
		t.Fatalf("short receipt cause=%q bytes=%d truncated=%t; want the whole cause untouched", cause, causeBytes, truncated)
	}
	if !strings.Contains(shortTyped.Message, short.Error()) {
		t.Fatalf("short Message = %q; want the cause", shortTyped.Message)
	}
	if strings.Contains(shortTyped.Message, policyCauseEllipsis) {
		t.Fatalf("short Message = %q; want no cut marker", shortTyped.Message)
	}
}
