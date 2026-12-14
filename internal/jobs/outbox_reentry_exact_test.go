package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type resultReentryLog struct {
	store  *Store
	target seam.JobTarget
	called atomic.Bool
	err    chan error
}

func (h *resultReentryLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *resultReentryLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *resultReentryLog) WithGroup(string) slog.Handler            { return h }
func (h *resultReentryLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "job result queued for the parent" && h.called.CompareAndSwap(false, true) {
		_, err := h.store.Get(ctx, h.target)
		h.err <- err
	}
	return nil
}

func TestSettleResultLogCanReenterJobsOwner(t *testing.T) {
	ctx := context.Background()
	h, err := homes.Open(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := NewStore(h, nil)
	owner := seam.HostProcessIdentity{MachineID: "machine", PID: 1, CreationToken: "creation"}
	target := seam.JobTarget{JobID: "result-job", JobAttemptID: "attempt"}
	at := time.Now().UTC()
	seed := body{Record: seam.JobRecord{JobTarget: target, JobStartIntent: seam.JobStartIntent{Owner: owner}, ReceiptID: "receipt", State: seam.JobAccepted, CreatedAt: at, UpdatedAt: at},
		Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTransferred, TransferCommandID: "transfer"}}
	if err = s.save(seed); err != nil {
		t.Fatal(err)
	}
	logger := &resultReentryLog{store: s, target: target, err: make(chan error, 1)}
	s.log = slog.New(logger)
	done := make(chan error, 1)
	go func() {
		_, err := s.Settle(ctx, target, owner, seam.JobSettlement{Outcome: seam.JobFailed, ReasonCode: "launch_failed", NoProcessCreated: true})
		done <- err
	}()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("result logger could not reenter Jobs")
	}
	if !logger.called.Load() {
		t.Fatal("result log was not delivered")
	}
	if err = <-logger.err; err != nil {
		t.Fatal(err)
	}
}

func TestOutboxRecordsOverDifferentRetainedStateOfSameResult(t *testing.T) {
	ctx := context.Background()
	s, h := observerFixture(t)
	defer h.Close()
	at := time.Now().UTC()
	target := seam.JobTarget{JobID: "state-job", JobAttemptID: "attempt"}
	result := seam.JobTerminalResult{Source: target, SourceReceiptID: "receipt", WaiterID: "waiter"}
	id := resultIdentity(result)
	row := seam.JobResultOutboxRecord{ResultID: id, Result: result, State: seam.JobResultPending, CreatedAt: at, UpdatedAt: at}
	seed := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, CreatedAt: at, UpdatedAt: at}, Delivery: &row}
	if err := s.save(seed); err != nil {
		t.Fatal(err)
	}
	local := row
	s.outbox[id] = &local
	s.outboxByJob[target] = id
	peer := row
	peer.State, peer.ReasonCode = seam.JobResultHeld, "peer_evidence"
	seed.Delivery = &peer
	if err := s.save(seed); err != nil {
		t.Fatal(err)
	}
	// The retained record says the same result is already held for another reason. The latest delivery is
	// recorded on top of it: no refusal, and the revision moves forward.
	if _, err := s.RecordJobResultDelivery(ctx, id, row.Revision, seam.JobResultDelivery{State: seam.JobResultHeld, ReasonCode: "latest"}); err != nil {
		t.Fatalf("delivery over a different retained state was refused: %v", err)
	}
	retained, err := s.loadRetained(target)
	if err != nil || retained.Delivery == nil || retained.Delivery.ReasonCode != "latest" || retained.Delivery.Revision != 1 {
		t.Fatalf("retained delivery: %+v %v", retained.Delivery, err)
	}
}

type unreadableReentryLog struct {
	store  *Store
	called atomic.Bool
	count  chan int
	err    chan error
}

func (h *unreadableReentryLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *unreadableReentryLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *unreadableReentryLog) WithGroup(string) slog.Handler            { return h }
func (h *unreadableReentryLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "job result not queued: parent transcript unreadable" && h.called.CompareAndSwap(false, true) {
		rows, err := h.store.PendingJobResults(ctx, 10)
		h.count <- len(rows)
		h.err <- err
	}
	return nil
}

func TestOutboxFailureLogReentryCanRetrySameJob(t *testing.T) {
	s, h := observerFixture(t)
	defer h.Close()
	if err := s.save(observerJob(true)); err != nil {
		t.Fatal(err)
	}
	logger := &unreadableReentryLog{store: s, count: make(chan int, 1), err: make(chan error, 1)}
	s.log = slog.New(logger)
	var attempts atomic.Int64
	observerFinish(t, func() error {
		_, err := s.RebuildOutbox(context.Background(), func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) {
			if attempts.Add(1) == 1 {
				return false, errors.New("synthetic unreadable transcript")
			}
			return false, nil
		})
		return err
	})
	if !logger.called.Load() {
		t.Fatal("failure log was not delivered")
	}
	if err := <-logger.err; err != nil {
		t.Fatal(err)
	}
	if count := <-logger.count; count != 1 {
		t.Fatalf("same-job retry was suppressed by the old claim: %d", count)
	}
}
