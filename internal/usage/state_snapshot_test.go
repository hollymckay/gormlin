package usage

import (
	"context"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// These tests hold the frozen-state contract the attempt book promises after
// the 2026-12-27 change to shared pointers: a stored state is never mutated in
// place, a read's pointer list keeps the state it selected even when a later
// writer replaces that id, and every path that hands a view outside the book
// detaches it, nested pointers included. Nothing here waits on a clock.

func snapshotKeepAll(*attemptState) bool { return true }
func snapshotLive(b *book, keep func(*attemptState) bool) []*attemptState {
	refs := b.selectRefs(func(segment, location) bool { return false }, keep)
	orderRefs(refs)
	out := make([]*attemptState, len(refs))
	for i, r := range refs {
		out[i] = r.live
	}
	return out
}
func snapshotRead(t *testing.T, b *book) []*attemptState {
	t.Helper()
	refs := b.selectRefs(func(segment, location) bool { return true }, snapshotKeepAll)
	orderRefs(refs)
	rows, err := b.read(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// snapshotAttempt builds one stored state. context window tokens and the
// observation's nested input count are the pointers a reader might touch.
func snapshotAttempt(id, conversation string, admitted time.Time, tokens int64) attemptState {
	windowTokens := tokens
	input := int64(9)
	return attemptState{view: seam.UsageAttemptView{
		Attribution: seam.UsageAttribution{
			AttemptID:           seam.OpaqueID(id),
			OperationID:         seam.OpaqueID("op-" + id),
			TraceID:             seam.OpaqueID("trace-" + id),
			ConversationID:      seam.OpaqueID(conversation),
			SelectedBinding:     seam.BindingCoordinate{AccountID: "acct", VendorModelID: "gpt-6-luna"},
			Metadata:            seam.UsageBindingMetadata{VendorID: "openai", BillingLaneID: "api", IntendedClass: "metered-api"},
			AdmittedAt:          admitted,
			ContextWindowTokens: &windowTokens,
		},
		Outcome:         "admitted",
		Coverage:        "pending",
		LastObservation: &seam.UsageObservation{Source: "provider", Scope: "request_cumulative", Last: &seam.UsageCounters{InputTokens: &input}},
	}}
}

func TestFrozenSharedStateSurvivesReplacementUnderSameID(t *testing.T) {
	b := newBook()
	clock := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	b.put(snapshotAttempt("att-shared", "conv-1", clock, 1024))
	shared := snapshotLive(b, snapshotKeepAll)
	if len(shared) != 1 {
		t.Fatalf("want one shared state, got %d", len(shared))
	}
	frozen := shared[0]

	// A later write for the same id is a replacement, not a mutation.
	second := snapshotAttempt("att-shared", "conv-1", clock, 2048)
	second.view.Outcome = "completed"
	b.put(second)

	if got := *frozen.view.Attribution.ContextWindowTokens; got != 1024 {
		t.Fatalf("the selected state changed under the reader: context tokens = %d, want 1024", got)
	}
	if frozen.view.Outcome != "admitted" {
		t.Fatalf("the selected state's outcome changed under the reader: %q", frozen.view.Outcome)
	}
	if ops := b.byOperation["op-att-shared"]; len(ops) != 1 || ops[0] != "att-shared" {
		t.Fatalf("replacing a state re-indexed its operation: %v", ops)
	}

	after := snapshotLive(b, snapshotKeepAll)
	if len(after) != 1 {
		t.Fatalf("a replacement left %d rows under one id", len(after))
	}
	if after[0] == frozen {
		t.Fatal("the replaced id still points at the state the earlier read selected")
	}
	if got := *after[0].view.Attribution.ContextWindowTokens; got != 2048 {
		t.Fatalf("the replacement is not the stored state: context tokens = %d, want 2048", got)
	}
	stored, ok := b.get("att-shared")
	if !ok || stored.view.Outcome != "completed" {
		t.Fatalf("get after replacement = %+v, %v; want the completed state", stored.view, ok)
	}
}

func TestReaderCopiesIsolateNestedPointerChanges(t *testing.T) {
	b := newBook()
	clock := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	b.put(snapshotAttempt("att-isolate", "conv-1", clock, 1024))
	shared := snapshotLive(b, snapshotKeepAll)
	if len(shared) != 1 {
		t.Fatalf("want one shared state, got %d", len(shared))
	}

	// matching detaches: writing through its nested pointers must not reach
	// the frozen state the shared list still holds.
	matching := snapshotRead(t, b)
	if len(matching) != 1 {
		t.Fatalf("want one detached state, got %d", len(matching))
	}
	*matching[0].view.Attribution.ContextWindowTokens = 9999
	*matching[0].view.LastObservation.Last.InputTokens = 77
	if got := *shared[0].view.Attribution.ContextWindowTokens; got != 1024 {
		t.Fatalf("matching aliased the stored context tokens: %d", got)
	}
	if got := *shared[0].view.LastObservation.Last.InputTokens; got != 9 {
		t.Fatalf("matching aliased the stored nested input count: %d", got)
	}

	// Reading views detaches the same way, at both pointer depths.
	detached := views(snapshotRead(t, b))
	*detached[0].Attribution.ContextWindowTokens = 4321
	*detached[0].LastObservation.Last.InputTokens = 55
	detached[0].Attribution.AttemptID = "att-rewritten"

	kept, ok := b.get("att-isolate")
	if !ok {
		t.Fatal("the stored state disappeared")
	}
	if *kept.view.Attribution.ContextWindowTokens != 1024 || *kept.view.LastObservation.Last.InputTokens != 9 {
		t.Fatalf("a detached view changed the store: %d/%d",
			*kept.view.Attribution.ContextWindowTokens, *kept.view.LastObservation.Last.InputTokens)
	}
	if kept.view.Attribution.AttemptID != "att-isolate" {
		t.Fatalf("a detached view renamed the stored attempt: %q", kept.view.Attribution.AttemptID)
	}

	// get returns its own deep copy.
	*kept.view.Attribution.ContextWindowTokens = 7
	*kept.view.LastObservation.Last.InputTokens = 8
	again, ok := b.get("att-isolate")
	if !ok || *again.view.Attribution.ContextWindowTokens != 1024 || *again.view.LastObservation.Last.InputTokens != 9 {
		t.Fatalf("a get copy changed the store: %+v", again.view)
	}

	fresh := views(snapshotRead(t, b))
	if *fresh[0].Attribution.ContextWindowTokens != 1024 || *fresh[0].LastObservation.Last.InputTokens != 9 {
		t.Fatalf("a later detached view saw an earlier reader's writes: %d/%d",
			*fresh[0].Attribution.ContextWindowTokens, *fresh[0].LastObservation.Last.InputTokens)
	}
}

func TestMissingAttemptsAnswerExplicitly(t *testing.T) {
	b := newBook()
	if st, ok := b.get("att-absent"); ok || st.view.Attribution.AttemptID != "" {
		t.Fatalf("get on an unknown id = %+v, %v; want the zero state and false", st.view, ok)
	}
	if operation, trace, ok := b.identity("att-absent"); ok || operation != "" || trace != "" {
		t.Fatalf("identity on an unknown id = %q, %q, %v; want empty ids and false", operation, trace, ok)
	}

	b.put(snapshotAttempt("att-known", "conv-1", time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC), 8))
	if operation, trace, ok := b.identity("att-known"); !ok || operation != "op-att-known" || trace != "trace-att-known" {
		t.Fatalf("identity on a stored id = %q, %q, %v", operation, trace, ok)
	}

	s := &Store{attempts: b}
	if attribution, ok := s.ContextAttempt("att-absent"); ok || attribution.AttemptID != "" {
		t.Fatalf("ContextAttempt on an unknown id = %+v, %v; want the zero attribution and false", attribution, ok)
	}
	if _, ok := s.ContextAttempt(""); ok {
		t.Fatal("ContextAttempt accepted an empty id")
	}
}

func TestEqualAdmissionTimesTieByDescendingAttemptID(t *testing.T) {
	b := newBook()
	clock := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"att-aa", "att-bb", "att-cc"} {
		b.put(snapshotAttempt(id, "conv-1", clock, 1))
	}
	b.put(snapshotAttempt("att-later", "conv-1", clock.Add(time.Second), 1))

	want := []string{"att-later", "att-cc", "att-bb", "att-aa"}
	for _, read := range []struct {
		name string
		list []*attemptState
	}{
		{"selectRefs", snapshotLive(b, snapshotKeepAll)},
		{"read", snapshotRead(t, b)},
	} {
		if len(read.list) != len(want) {
			t.Fatalf("%s returned %d states, want %d", read.name, len(read.list), len(want))
		}
		for i, id := range want {
			if got := string(read.list[i].view.Attribution.AttemptID); got != id {
				t.Fatalf("%s[%d] = %s, want %s (same clocks tie by attempt id descending)", read.name, i, got, id)
			}
		}
	}
}

// TestNewestContextFirstKeepsDescendingAttemptIDOnAClockTie covers requests no
// sequence orders: newestContextFirst keeps the book's clock order, so equal
// admission times tie the same way matching does.
func TestNewestContextFirstKeepsDescendingAttemptIDOnAClockTie(t *testing.T) {
	b := newBook()
	clock := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	b.put(snapshotAttempt("att-tie-a", "conv-1", clock, 1))
	b.put(snapshotAttempt("att-tie-b", "conv-1", clock, 2))

	states := snapshotLive(b, snapshotKeepAll)
	newestContextFirst(states)
	if len(states) != 2 || states[0].view.Attribution.AttemptID != "att-tie-b" || states[1].view.Attribution.AttemptID != "att-tie-a" {
		t.Fatalf("clock tie order = %v, want att-tie-b then att-tie-a", attributedIDs(states))
	}
}

func TestContextReadOrdersBySequenceAndLimitsDetachedDetail(t *testing.T) {
	b := newBook()
	clock := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// The sequence, not the clock, orders these: generation 2 was admitted
	// earliest and generation 1's first dispatch latest.
	newest := snapshotAttempt("att-gen2", "conv-1", clock, 100)
	newest.view.Attribution.Generation = 2
	newest.view.Attribution.DispatchOrdinal = 1
	newest.view.Attribution.OperationID = "op-next"
	newerOrdinal := snapshotAttempt("att-gen1-ord2", "conv-1", clock.Add(2*time.Second), 200)
	newerOrdinal.view.Attribution.Generation = 1
	newerOrdinal.view.Attribution.DispatchOrdinal = 2
	newerOrdinal.view.Attribution.OperationID = "op-shared"
	olderOrdinal := snapshotAttempt("att-gen1-ord1", "conv-1", clock.Add(3*time.Second), 300)
	olderOrdinal.view.Attribution.Generation = 1
	olderOrdinal.view.Attribution.DispatchOrdinal = 1
	olderOrdinal.view.Attribution.OperationID = "op-shared"

	// Neither of these measures the conversation's context.
	compaction := snapshotAttempt("att-compaction", "conv-1", clock.Add(4*time.Second), 400)
	compaction.view.Attribution.Purpose = seam.PurposeContextCompaction
	compaction.view.Attribution.Generation = 3
	compaction.view.Attribution.DispatchOrdinal = 1
	otherConversation := snapshotAttempt("att-other", "conv-2", clock.Add(5*time.Second), 500)
	otherConversation.view.Attribution.Generation = 4
	otherConversation.view.Attribution.DispatchOrdinal = 1

	for _, st := range []attemptState{newest, newerOrdinal, olderOrdinal, compaction, otherConversation} {
		b.put(st)
	}

	s := &Store{attempts: b}
	got, err := s.RecentConversationAttempts(context.Background(), "conv-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit 2 returned %d views: %v", len(got), viewIDs(got))
	}
	if got[0].Attribution.AttemptID != "att-gen2" || got[1].Attribution.AttemptID != "att-gen1-ord2" {
		t.Fatalf("context read order = %v, want att-gen2 then att-gen1-ord2 (sequence, then limit drops the oldest)", viewIDs(got))
	}

	// The limited result is detached detail: writing through its nested
	// pointers must not reach either kept state or the store.
	*got[0].Attribution.ContextWindowTokens = 9999
	*got[0].LastObservation.Last.InputTokens = 42
	kept, ok := b.get("att-gen2")
	if !ok {
		t.Fatal("the newest kept state disappeared")
	}
	if *kept.view.Attribution.ContextWindowTokens != 100 || *kept.view.LastObservation.Last.InputTokens != 9 {
		t.Fatalf("the limited read aliased its store: %d/%d",
			*kept.view.Attribution.ContextWindowTokens, *kept.view.LastObservation.Last.InputTokens)
	}
	dropped := snapshotLive(b, func(st *attemptState) bool {
		return st.view.Attribution.AttemptID == "att-gen1-ord1"
	})
	if len(dropped) != 1 {
		t.Fatalf("the attempt the limit dropped is not still stored: %d", len(dropped))
	}
}

func attributedIDs(states []*attemptState) []seam.OpaqueID {
	out := make([]seam.OpaqueID, len(states))
	for i, st := range states {
		out[i] = st.view.Attribution.AttemptID
	}
	return out
}

func viewIDs(views []seam.UsageAttemptView) []seam.OpaqueID {
	out := make([]seam.OpaqueID, len(views))
	for i, v := range views {
		out[i] = v.Attribution.AttemptID
	}
	return out
}
