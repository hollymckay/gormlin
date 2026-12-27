package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestReplayGuardDetachedResultRecoveryRefillsAndRetries(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, log)
	stamp := time.Now().UTC()
	seed := func(i int) {
		id := seam.OpaqueID(fmt.Sprintf("j%04d", i))
		target := seam.JobTarget{JobID: id, JobAttemptID: "attempt"}
		b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, ReasonCode: "interrupted", CreatedAt: stamp.Add(time.Duration(i) * time.Millisecond), UpdatedAt: stamp}, Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer", JobForegroundIntent: seam.JobForegroundIntent{Parent: seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: id}}}}}
		if err := s.save(b); err != nil {
			t.Fatal(err)
		}
	}
	seed(0)
	// A failed save owes a retry even if the overflow scan frees the queue.
	t.Run("EvidenceSave", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory write permissions")
		}
		dir := filepath.Join(h.Files.Root(), jobfiles.KindFolder(Kind))
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(dir, info.Mode().Perm()); err != nil {
				t.Error(err)
			}
		})
		if n, failed, err := s.RecoverJobResults(ctx); err != nil || n != 0 || failed != 1 {
			t.Errorf("failed evidence save: queued=%d failures=%d err=%v", n, failed, err)
		}
		s.queued.overflow.Store(true)
		if rows, retry, err := s.QueuedJobResultsForDelivery(ctx, 1); err != nil || len(rows) != 0 || !retry {
			t.Errorf("overflow save: rows=%d retry=%t err=%v", len(rows), retry, err)
		}
	})
	for i := 1; i < 505; i++ {
		seed(i)
	}
	if err := h.Jobs.Archive("j0001"); err != nil {
		t.Fatal(err)
	}
	done := map[seam.OpaqueID]bool{}
	if _, err := s.RebuildOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 300 && len(done) < 504; pass++ {
		rows, err := s.PendingJobResults(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			id := row.Result.Source.JobID
			pub := seam.JobResultPublication{ResultID: row.ResultID, ReceiptID: "publication", Wake: seam.WakeAdmission{SchemaVersion: seam.WakeAdmissionSchema, WorkOriginID: "wake", CommandID: "command", OperationID: "operation", TraceID: "trace", ReceiptID: "wake-receipt", ProducerRevision: 1, WakeSequence: 1, Frame: seam.FrameCoordinate{FrameID: "frame"}}}
			if _, err := s.RecordJobResultDelivery(ctx, row.ResultID, row.Revision, seam.JobResultDelivery{State: seam.JobResultEnrolled, Publication: &pub}); err != nil {
				t.Fatal(err)
			}
			done[id] = true
		}
	}
	if len(s.outbox) != 0 || len(s.outboxByJob) != 0 {
		t.Fatalf("settled entries remained in bounded queue: %d/%d", len(s.outbox), len(s.outboxByJob))
	}
	if len(done) != 504 {
		t.Fatalf("expected 504 readable results, got %d", len(done))
	}
	archived, err := s.loadRetained(seam.JobTarget{JobID: "j0001"})
	if err != nil || archived.Delivery != nil || done["j0001"] {
		t.Fatalf("archived job unexpectedly entered recovery: %v", err)
	}
	// An enrolled result with its saved publication is delivered across a restart: it is not queued
	// again, and the job file keeps its stable result identity.
	restarted := NewStore(h, log)
	if _, err := restarted.RebuildOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	expected := resultIdentity(seam.JobTerminalResult{Source: seam.JobTarget{JobID: "j0000", JobAttemptID: "attempt"}, SourceReceiptID: "receipt", WaiterID: "waiter"})
	held, _, err := restarted.ReadJobResultSource(ctx, expected)
	if err == nil || held.ResultID != "" {
		t.Fatalf("delivered result was queued again: %+v %v", held, err)
	}
	saved, err := restarted.loadRetained(seam.JobTarget{JobID: "j0000"})
	if err != nil || saved.Delivery == nil || saved.Delivery.ResultID != expected {
		t.Fatalf("stable result identity lost: %v", err)
	}
}

func TestReplayGuardRecoveryPastDamagedJob(t *testing.T) {
	ctx := context.Background()
	f := newHeldFixture(t)
	f.reader.status.State = seam.JobResultParentEnded
	_, healthy := finishOutboxIsolationJob(t, f.store, "healthy")
	bad, err := f.homes.Jobs.Read("job")
	if err != nil {
		t.Fatal(err)
	}
	bad.ID, bad.Body = "damaged", []byte(`"invalid body"`)
	bad.CreatedAt = bad.CreatedAt.Add(-time.Hour)
	if err := f.homes.Jobs.Write(bad); err != nil {
		t.Fatal(err)
	}
	s := NewStore(f.homes, f.store.log)
	s.SetJobResultResolutionDependencies(f.reader, nil)
	if _, failed, err := s.RecoverJobResults(ctx); err != nil || failed < 1 {
		t.Errorf("damaged job: failures=%d err=%v", failed, err)
	}
	if rows, err := s.QueuedJobResults(ctx, 1); err != nil || len(rows) != 1 || rows[0].ResultID != healthy.ResultID {
		t.Errorf("healthy sibling: queued=%d err=%v", len(rows), err)
	}
	_, row, err := s.ReadForeground(ctx, seam.JobTarget{JobID: "job", JobAttemptID: "attempt"})
	if err != nil || row == nil || row.State != seam.JobResultDismissed {
		t.Errorf("ended parent's hold not dismissed: err=%v", err)
	}
}
