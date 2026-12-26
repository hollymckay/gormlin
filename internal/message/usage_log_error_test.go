package message

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// gormlin_bugs:434: the child result said 'Ollama cloud through the local server
// is unavailable. Check this account's provider setup in Admin.' for a turn whose
// provider answered HTTP 200 and only the usage line failed. A surfaced
// usage-finalization failure must name the usage log instead.
func TestUsageLogFailureNamesTheUsageLogNotTheProviderRoute(t *testing.T) {
	typed := seam.TypedError{Code: seam.CodeRouteUnavailable, Phase: seam.PhaseTransport,
		Message: "Ollama cloud through the local server is unavailable. Check this account's provider setup in Admin."}
	err := asUsageLogFailure(fmt.Errorf("usage finalization: %w",
		errors.New("open usage/2026-11.jsonl: The process cannot access the file because it is being used by another process.")))
	got := usageLogFailure(typed, err)
	if strings.Contains(got.Message, "unavailable") || strings.Contains(got.Message, "provider setup") {
		t.Fatalf("surfaced message still blames the provider route: %q", got.Message)
	}
	if !strings.Contains(got.Message, "usage log") || !strings.Contains(got.Message, "usage/2026-11.jsonl") {
		t.Fatalf("surfaced message does not name the usage log: %q", got.Message)
	}
	if got.UnderlyingCause.Source != "internal/usage" || got.UnderlyingCause.Type != "usage_log_write_failed" ||
		!strings.Contains(got.UnderlyingCause.Message, "usage/2026-11.jsonl") {
		t.Fatalf("cause = %+v, want the usage log named", got.UnderlyingCause)
	}
	if got.Code != seam.CodeRouteUnavailable || got.Phase != seam.PhaseTransport {
		t.Fatalf("code/phase = %s/%s; the classification stays, only the wording is corrected", got.Code, got.Phase)
	}
}
