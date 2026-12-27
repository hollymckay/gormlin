package actionlog

import (
	"strconv"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Callers must never see another action through an evicted or foreign reference.
func TestEvictedGenerationRefIsRefused(t *testing.T) {
	r := NewRecorder()
	record := func(conversation, op string) {
		r.Record(conversation, op, seam.StreamEvent{
			EventType: seam.StreamToolStarted,
			ToolEvent: &seam.ToolStreamPayload{ToolCallID: seam.OpaqueID(op), Name: "lookup"},
		})
	}
	ref := func(op string) int64 {
		t.Helper()
		p, err := list(r, op, request{Limit: 1})
		if err != nil || len(p.Actions) != 1 || p.Actions[0].CallID != op || p.Actions[0].StartSequence <= 0 {
			t.Fatalf("list(%s) = %+v, %v", op, p, err)
		}
		return p.Actions[0].StartSequence
	}

	record("A", "old")
	old := ref("old")
	for i := 0; i < maxConversations; i++ {
		id := strconv.Itoa(i)
		record(id, id)
	}
	record("A", "new")
	const stale = " is from an earlier recording of this conversation; call list for current references"
	if got, err := detail(r, "new", old); err == nil || err.Error() != "ERR-ACTION-LOG-STALE: start_sequence"+stale || got.CallID != "" {
		t.Fatalf("detail(old ref) returned call %q, %v; want STALE without a call", got.CallID, err)
	}
	if got, err := detail(r, "new", ref("new")); err != nil || got.CallID != "new" {
		t.Fatalf("detail(new ref) returned call %q, %v", got.CallID, err)
	}
	if p, err := list(r, "new", request{Limit: 1, BeforeSequence: old}); err == nil || err.Error() != "ERR-ACTION-LOG-STALE: before_sequence"+stale || len(p.Actions) != 0 {
		t.Fatalf("list(old cursor) = %+v, %v; want STALE without actions", p, err)
	}
	record("B", "foreign")
	if got, err := detail(r, "new", ref("foreign")); err == nil || err.Error() != "ERR-ACTION-LOG-NOT-FOUND: start_sequence is not a retained call in this conversation" || got.CallID != "" {
		t.Fatalf("detail(foreign ref) returned call %q, %v; want NOT-FOUND without a call", got.CallID, err)
	}
}
