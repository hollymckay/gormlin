package palace

// whiff_budget_test.go — targeted regression support for the automatic
// whiff's expensive message-path failures: a whiff that threw away every
// candidate of a database because an agent wrote a memory while it ran, a
// whiff whose own deadline cut a slow embedding short so the memories were
// never searched, and a cancelled caller that must still end the run.
//
// The whiff holds no time budget of its own (gormlin_bugs:148, Jeff
// 2026-11-27): an embedding request is bounded by the operator's
// memory_embedding_timeout where the request is made, and by nothing a caller
// wraps around the run. Waiting is not a fault.

import (
	"context"

	"strings"

	"testing"
)

// TestWhiffLongMessageStillStirsMemories: a prose segment longer than recall's
// query limit used to be refused (recall_query_too_long) and contributed
// nothing. Its leading text up to the limit is asked instead.
func TestWhiffLongMessageStillStirsMemories(t *testing.T) {
	const words = "orchard irrigation schedule drip valves pump "
	f := newWhiffFixture(t, []whiffFixtureMemory{
		{"orchard irrigation schedule", strings.Repeat(words, 3)},
	}, 40)
	prompt := "Remind me about the " + strings.Repeat(words, 110)
	if len(prompt) <= 4096 {
		t.Fatalf("prompt is %d bytes; the test needs one longer than the recall query limit", len(prompt))
	}
	f.logs.reset()
	observation := f.pipeline(f.store, f.recall).Run(context.Background(), prompt, "")

	if observation.Degraded {
		t.Fatalf("long message degraded the whiff: %s", observation.DegradedCause)
	}
	if observation.PromptSegments != 1 || observation.Considered == 0 || len(observation.Payload.Hits) == 0 {
		t.Fatalf("segments=%d considered=%d hits=%d; want the one long segment to return candidates",
			observation.PromptSegments, observation.Considered, len(observation.Payload.Hits))
	}
	if got := observation.Payload.Hits[0].Subject; got != "orchard irrigation schedule" {
		t.Fatalf("hit = %q, want the orchard memory", got)
	}
	if query := whiffRecallQuery(prompt); len(query) > 4096 || !strings.HasPrefix(prompt, query) {
		t.Fatalf("bounded query is %d bytes and a prefix=%v", len(query), strings.HasPrefix(prompt, query))
	}
}
