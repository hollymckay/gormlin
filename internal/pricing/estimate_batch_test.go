package pricing

// Bulk attempt lookup is compared against records added directly to memory:
// ids are walked in input order, each nonempty id repeats its attempt's
// estimates oldest first by insertion (never by CalculatedAt), blank and
// unknown ids add nothing, and the answer is a fresh copy that can be mutated
// without touching the store.

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func newBatchLookupStore() *Store {
	return &Store{mem: newMemory(), log: slog.New(slog.DiscardHandler)}
}

func addBatchLookupEstimate(t *testing.T, store *Store, attempt, label, amount string, at time.Time) {
	t.Helper()
	priced := amount
	rec := &estimateRecord{result: seam.PricingEstimate{
		EstimateID:   seam.OpaqueID("estimate-" + label),
		AttemptID:    seam.OpaqueID(attempt),
		Kind:         seam.PricingEstimatedAPI,
		Amount:       &priced,
		Coverage:     "complete",
		CalculatedAt: at,
	}}
	if dropped := store.mem.addEstimate(rec); len(dropped) != 0 {
		t.Fatalf("adding estimate %s dropped %v", label, dropped)
	}
}

func checkBatchLookupSequence(t *testing.T, label string, got []seam.PricingEstimate, wantIDs, wantAmounts []string) {
	t.Helper()
	if len(got) != len(wantIDs) {
		t.Fatalf("%s: got %d estimates, want %d", label, len(got), len(wantIDs))
	}
	for i := range wantIDs {
		if string(got[i].EstimateID) != wantIDs[i] {
			t.Fatalf("%s: result %d estimate id = %q, want %q", label, i, got[i].EstimateID, wantIDs[i])
		}
		if got[i].AttemptID == "" {
			t.Fatalf("%s: result %d carries no attempt id", label, i)
		}
		if got[i].Amount == nil {
			t.Fatalf("%s: result %d carries no amount", label, i)
		}
		if *got[i].Amount != wantAmounts[i] {
			t.Fatalf("%s: result %d amount = %q, want %q", label, i, *got[i].Amount, wantAmounts[i])
		}
	}
}

func TestEstimatesByAttemptIDsEmptyAndMissing(t *testing.T) {
	store := newBatchLookupStore()
	got, err := store.EstimatesByAttemptIDs(context.Background(), nil)
	if err != nil {
		t.Fatalf("empty lookup: %v", err)
	}
	if got == nil {
		t.Fatalf("empty lookup returned nil, want a nonnil empty result")
	}
	if len(got) != 0 {
		t.Fatalf("empty lookup returned %d estimates, want 0", len(got))
	}

	addBatchLookupEstimate(t, store, "attempt-known", "known", "1.00", time.Now().UTC())
	got, err = store.EstimatesByAttemptIDs(context.Background(), []seam.OpaqueID{"", "attempt-unknown", ""})
	if err != nil {
		t.Fatalf("missing lookup: %v", err)
	}
	if got == nil {
		t.Fatalf("missing lookup returned nil, want a nonnil empty result")
	}
	if len(got) != 0 {
		t.Fatalf("missing lookup returned %d estimates, want 0", len(got))
	}
}

func TestEstimatesByAttemptIDsOrderBlankAndRepeated(t *testing.T) {
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store := newBatchLookupStore()
	// Inverted times: the record added first is dated later. Results follow
	// insertion order (oldest first), not CalculatedAt.
	addBatchLookupEstimate(t, store, "attempt-a", "a-first", "2.00", base.Add(2*time.Minute))
	addBatchLookupEstimate(t, store, "attempt-a", "a-second", "0.50", base)
	addBatchLookupEstimate(t, store, "attempt-b", "b-only", "7.25", base)
	addBatchLookupEstimate(t, store, "attempt-c", "c-first", "0.10", base)
	addBatchLookupEstimate(t, store, "attempt-c", "c-second", "0.20", base.Add(time.Minute))

	ids := []seam.OpaqueID{"attempt-a", "", "attempt-missing", "attempt-b", "attempt-a", "attempt-c", "", "attempt-b"}
	got, err := store.EstimatesByAttemptIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	checkBatchLookupSequence(t, "ordered lookup", got,
		[]string{"estimate-a-first", "estimate-a-second", "estimate-b-only", "estimate-a-first", "estimate-a-second", "estimate-c-first", "estimate-c-second", "estimate-b-only"},
		[]string{"2.00", "0.50", "7.25", "2.00", "0.50", "0.10", "0.20", "7.25"})
	if !got[0].CalculatedAt.Equal(base.Add(2 * time.Minute)) {
		t.Fatalf("first result calculated at %v, want the record's own %v", got[0].CalculatedAt, base.Add(2*time.Minute))
	}
}

func TestEstimatesByAttemptIDsManyRepeatedInputs(t *testing.T) {
	const attempts = 210
	const inputs = 400
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store := newBatchLookupStore()
	for i := 0; i < attempts; i++ {
		addBatchLookupEstimate(t, store,
			fmt.Sprintf("attempt-many-%03d", i), fmt.Sprintf("many-%03d", i),
			fmt.Sprintf("%d.25", i), base.Add(time.Duration(i)*time.Second))
	}
	ids := make([]seam.OpaqueID, 0, inputs)
	wantIDs := make([]string, 0, inputs)
	wantAmounts := make([]string, 0, inputs)
	for i := 0; i < inputs; i++ {
		if i%37 == 0 {
			ids = append(ids, "")
			continue
		}
		n := i % attempts
		ids = append(ids, seam.OpaqueID(fmt.Sprintf("attempt-many-%03d", n)))
		wantIDs = append(wantIDs, fmt.Sprintf("estimate-many-%03d", n))
		wantAmounts = append(wantAmounts, fmt.Sprintf("%d.25", n))
	}
	got, err := store.EstimatesByAttemptIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	checkBatchLookupSequence(t, "many repeated inputs", got, wantIDs, wantAmounts)
}

func TestEstimatesByAttemptIDsInputLargerThanBound(t *testing.T) {
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store := newBatchLookupStore()
	addBatchLookupEstimate(t, store, "attempt-hot", "hot", "0.25", base)
	ids := make([]seam.OpaqueID, maxEstimates+3)
	for i := range ids {
		ids[i] = "attempt-hot"
	}
	got, err := store.EstimatesByAttemptIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("lookup of %d ids: %v", len(ids), err)
	}
	if got == nil {
		t.Fatalf("lookup returned nil, want a nonnil result")
	}
	if len(got) != len(ids) {
		t.Fatalf("got %d estimates for %d ids, want %d", len(got), len(ids), len(ids))
	}
	for i := range got {
		if got[i].EstimateID != "estimate-hot" || got[i].AttemptID != "attempt-hot" {
			t.Fatalf("result %d = %q for %q, want estimate-hot for attempt-hot", i, got[i].EstimateID, got[i].AttemptID)
		}
		if got[i].Amount == nil || *got[i].Amount != "0.25" {
			t.Fatalf("result %d amount = %v, want 0.25", i, got[i].Amount)
		}
	}
}

func TestEstimatesByAttemptIDsReturnsCopy(t *testing.T) {
	store := newBatchLookupStore()
	addBatchLookupEstimate(t, store, "attempt-copy", "copy", "3.50", time.Now().UTC())
	ids := []seam.OpaqueID{"attempt-copy", "attempt-copy"}
	got, err := store.EstimatesByAttemptIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d estimates, want 2", len(got))
	}
	got[0].EstimateID = "mutated-estimate"
	got[0].AttemptID = "mutated-attempt"
	got[0].Coverage = "mutated"
	stored, err := store.EstimateByID(context.Background(), "estimate-copy")
	if err != nil {
		t.Fatalf("stored estimate: %v", err)
	}
	if stored.EstimateID != "estimate-copy" || stored.AttemptID != "attempt-copy" || stored.Coverage != "complete" {
		t.Fatalf("store changed by mutating a result: id %q attempt %q coverage %q", stored.EstimateID, stored.AttemptID, stored.Coverage)
	}
	again, err := store.EstimatesByAttemptIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("second lookup: %v", err)
	}
	if len(again) != 2 || again[0].EstimateID != "estimate-copy" || again[0].AttemptID != "attempt-copy" {
		t.Fatalf("second lookup shares a mutated result: %+v", again)
	}
}
