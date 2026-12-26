package browser

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// gormlin_bugs:786: a refused evaluate is an error the agent reads. The refusal
// returned no context, a deferred step used it, and on Windows the app died.
func TestRefusedEvaluateReturnsItsRefusal(t *testing.T) {
	f := &Family{AdmitMutation: func(context.Context, string) (context.Context, error) {
		return nil, errors.New("browser ownership: transition_busy")
	}}
	_, err := readPageCall(t, f, map[string]any{"action": "evaluate", "script": "1"})
	if err == nil || !strings.Contains(err.Error(), "transition_busy") {
		t.Fatalf("refusal = %v, want its cause transition_busy", err)
	}
}
