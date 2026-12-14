package jobs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// deferredStore saves n terminal command jobs whose results no transcript holds.
func deferredStore(t *testing.T, n int) (*Store, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(h, log)
	stamp := time.Now().UTC()
	for i := 0; i < n; i++ {
		id := seam.OpaqueID(fmt.Sprintf("j%04d", i))
		target := seam.JobTarget{JobID: id, JobAttemptID: "attempt"}
		b := body{Record: seam.JobRecord{JobTarget: target, ReceiptID: "receipt", State: seam.JobTerminal, Outcome: seam.JobInterrupted, ReasonCode: "interrupted", CreatedAt: stamp.Add(time.Duration(i) * time.Millisecond), UpdatedAt: stamp},
			Waiter: &seam.JobWaiter{JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}}, State: seam.JobWaiterTerminal, TransferCommandID: "transfer",
				JobForegroundIntent: seam.JobForegroundIntent{Parent: seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: "parent"}}}}}
		if err := s.save(b); err != nil {
			t.Fatal(err)
		}
	}
	return s, &logs
}

func queuedJobs(s *Store) map[seam.OpaqueID]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[seam.OpaqueID]int{}
	for _, row := range s.outbox {
		out[row.Result.Source.JobID]++
	}
	return out
}

func TestObserverInstallsSynchronouslyAndQueuesNothing(t *testing.T) {
	s, _ := deferredStore(t, 3)
	ctx := context.Background()
	if _, err := s.PendingResultsForConversation(ctx, "parent"); err == nil {
		t.Fatal("archive check ran without a transcript observer")
	}
	if err := s.InstallResultObserver(func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingResultsForConversation(ctx, "parent")
	if err != nil || len(pending) != 3 {
		t.Fatalf("observer not usable right after install: %v %v", pending, err)
	}
	if q := queuedJobs(s); len(q) != 0 {
		t.Fatalf("installing the observer queued rows: %v", q)
	}
	if err := s.InstallResultObserver(nil); err == nil {
		t.Fatal("nil observer accepted")
	}
}

func TestDeferredRecoveryQueuesTheSameRowsAsRebuild(t *testing.T) {
	ctx := context.Background()
	observe := func(_ context.Context, id seam.OpaqueID, _ string, _ time.Time) (bool, error) { return false, nil }
	eager, _ := deferredStore(t, 5)
	if _, err := eager.RebuildOutbox(ctx, observe); err != nil {
		t.Fatal(err)
	}
	later, logs := deferredStore(t, 5)
	var woken atomic.Int32
	later.ObserveQueuedResults(func() { woken.Add(1) })
	if err := later.InstallResultObserver(observe); err != nil {
		t.Fatal(err)
	}
	if q := queuedJobs(later); len(q) != 0 {
		t.Fatalf("rows queued before the deferred pass: %v", q)
	}
	out, err := later.RecoverOutbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, got := queuedJobs(eager), queuedJobs(later)
	if len(want) != 5 || len(got) != 5 {
		t.Fatalf("rows differ: synchronous %v, deferred %v", want, got)
	}
	for id := range want {
		if got[id] != 1 {
			t.Fatalf("job %s queued %d times by the deferred pass", id, got[id])
		}
	}
	if out.Examined != 5 || out.Queued != 5 || out.Transcripts != 5 || out.Unreadable != 0 || woken.Load() != 1 {
		t.Fatalf("unexpected pass result %+v, wakes %d", out, woken.Load())
	}
	line := logs.String()
	for _, key := range []string{"job result rebuild complete", "examined=5", "queued=5", "unreadable=0", "transcripts_read=5", "elapsed_ms="} {
		if !strings.Contains(line, key) {
			t.Fatalf("completion line lacks %q:\n%s", key, line)
		}
	}
}

func TestRecoveryWithoutObserverFailsLoudly(t *testing.T) {
	s, logs := deferredStore(t, 1)
	if _, err := s.RecoverOutbox(context.Background()); err == nil {
		t.Fatal("recovery ran without an observer")
	}
	if !strings.Contains(logs.String(), "job result rebuild failed") || !strings.Contains(logs.String(), "cause=") {
		t.Fatalf("failure was not logged with its cause:\n%s", logs.String())
	}
}

// A job whose result queued itself while the deferred pass was reading its parent transcript is delivered
// once: the pass finds the row and adds nothing.
func TestResultArrivingDuringDeferredRecoveryIsQueuedOnce(t *testing.T) {
	s, _ := deferredStore(t, 3)
	ctx := context.Background()
	raced := false
	if err := s.InstallResultObserver(func(_ context.Context, id seam.OpaqueID, _ string, _ time.Time) (bool, error) {
		if raced {
			return false, nil
		}
		raced = true
		// The job finishing now: the live path inserts its row under the store lock.
		target := seam.JobTarget{JobID: "j0000", JobAttemptID: "attempt"}
		s.mu.Lock()
		s.insertResult(seam.JobTerminalResult{SchemaVersion: seam.JobTerminalResultSchema, Source: target, SourceReceiptID: "receipt", WaiterID: "waiter"}, time.Now().UTC())
		s.mu.Unlock()
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Examination starts at the oldest retained job, j0000, which is the one that races.
	out, err := s.RecoverOutbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := queuedJobs(s)
	if len(got) != 3 || got["j0000"] != 1 || out.Queued != 2 {
		t.Fatalf("raced result queued %v, pass queued %d (want each job once, pass adding 2)", got, out.Queued)
	}
}
