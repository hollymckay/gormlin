package jobs

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestOutboxObserverCanReenterPending(t *testing.T) {
	ctx := context.Background()
	h, err := homes.Open(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, nil)
	target := seam.JobTarget{JobID: "recursive", JobAttemptID: "attempt"}
	at := time.Now().UTC()
	b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, ReasonCode: "interrupted", CreatedAt: at, UpdatedAt: at}, Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer"}}
	if err := s.save(b); err != nil {
		t.Fatal(err)
	}
	calls := 0
	observe := func(ctx context.Context, _ seam.OpaqueID, _ string, _ time.Time) (bool, error) {
		calls++
		_, err := s.PendingJobResults(ctx, 1)
		return false, err
	}
	done := make(chan error, 1)
	go func() { _, err := s.RebuildOutbox(ctx, observe); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recursive observer blocked")
	}
	if calls != 1 {
		t.Fatalf("observer called %d times", calls)
	}
	rows, err := s.PendingJobResults(ctx, 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("result was not retained: %d %v", len(rows), err)
	}
}
