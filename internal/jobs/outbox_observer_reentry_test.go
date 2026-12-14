package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func observerFixture(t *testing.T) (*Store, *homes.Homes) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(h, log), h
}

func observerJob(terminal bool) body {
	target := seam.JobTarget{JobID: "observer-job", JobAttemptID: "attempt"}
	record := seam.JobRecord{JobTarget: target, ReceiptID: "receipt", CreatedAt: time.Now().UTC()}
	if !terminal {
		return body{Record: record}
	}
	record.State, record.Outcome = seam.JobTerminal, seam.JobInterrupted
	return body{Record: record, Waiter: &seam.JobWaiter{
		JobWaiterTarget: seam.JobWaiterTarget{JobWaiterIdentity: seam.JobWaiterIdentity{JobTarget: target, WaiterID: "waiter"}},
		State:           seam.JobWaiterTerminal, TransferCommandID: "transfer",
		JobForegroundIntent: seam.JobForegroundIntent{Parent: seam.JobParent{Conversation: seam.ConversationCoordinate{ConversationID: "parent"}}},
	}}
}

type observerReadSink struct {
	store *Store
	mu    sync.Mutex
	calls int
	err   error
}

func (sink *observerReadSink) Changed(_ seam.StateTopic, _ string, _ int64) {
	ids, err := sink.store.PendingResultsForConversation(context.Background(), "parent")
	if err == nil && len(ids) != 0 {
		err = fmt.Errorf("nonterminal job returned as pending: %v", ids)
	}
	sink.mu.Lock()
	sink.calls++
	if err != nil {
		sink.err = err
	}
	sink.mu.Unlock()
}

func observerFinish(t *testing.T, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("observer operation blocked")
	}
}

func TestObserverNonterminalSaveNotificationRead(t *testing.T) {
	s, h := observerFixture(t)
	var observations atomic.Int64
	if _, err := s.RebuildOutbox(context.Background(), func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) {
		observations.Add(1)
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	sink := &observerReadSink{store: s}
	h.Jobs.SetStateChangeSink(sink)
	// The sink runs on the save stack while Jobs.mu is still held. The saved
	// job is nonterminal, so the transcript observer itself is not called.
	observerFinish(t, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.save(observerJob(false))
	})
	sink.mu.Lock()
	calls, err := sink.calls, sink.err
	sink.mu.Unlock()
	if calls == 0 || err != nil || observations.Load() != 0 {
		t.Fatalf("notification calls=%d error=%v transcript observations=%d", calls, err, observations.Load())
	}
}

func TestObserverPendingResultCanReadJobs(t *testing.T) {
	s, _ := observerFixture(t)
	if err := s.save(observerJob(true)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	observer := func(ctx context.Context, id seam.OpaqueID, source string, _ time.Time) (bool, error) {
		if id != "parent" || source != JobResultSourceRef("observer-job") {
			return false, fmt.Errorf("unexpected parent/source: %s %s", id, source)
		}
		calls.Add(1)
		_, err := s.List(ctx, seam.JobListQuery{})
		return true, err
	}
	observerFinish(t, func() error {
		_, err := s.RebuildOutbox(context.Background(), observer)
		return err
	})
	calls.Store(0)
	observerFinish(t, func() error {
		ids, err := s.PendingResultsForConversation(context.Background(), "parent")
		if err == nil && len(ids) != 0 {
			return fmt.Errorf("committed result remained pending: %v", ids)
		}
		return err
	})
	if calls.Load() != 1 {
		t.Fatalf("observer called %d times, want one", calls.Load())
	}
}

func TestObserverReplacementConcurrentReads(t *testing.T) {
	s, _ := observerFixture(t)
	if err := s.save(observerJob(true)); err != nil {
		t.Fatal(err)
	}
	observer := func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return true, nil }
	if _, err := s.RebuildOutbox(context.Background(), observer); err != nil {
		t.Fatal(err)
	}
	observerFinish(t, func() error {
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				fn := func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return true, nil }
				if _, err := s.RebuildOutbox(context.Background(), fn); err != nil {
					errs <- err
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if ids, err := s.PendingResultsForConversation(context.Background(), "parent"); err != nil || len(ids) != 0 {
					errs <- fmt.Errorf("pending=%v: %w", ids, err)
					return
				}
			}
		}()
		wg.Wait()
		close(errs)
		for err := range errs {
			return err
		}
		return nil
	})
}

func TestObserverUnavailableAndErrorPreserved(t *testing.T) {
	s, _ := observerFixture(t)
	if _, err := s.PendingResultsForConversation(context.Background(), "parent"); err == nil {
		t.Fatal("missing observer was accepted")
	}
	if _, err := s.RebuildOutbox(context.Background(), nil); err == nil {
		t.Fatal("nil observer was accepted")
	}
	want := errors.New("transcript unreadable")
	if _, err := s.RebuildOutbox(context.Background(), func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) {
		return false, want
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RebuildOutbox(context.Background(), nil); err == nil {
		t.Fatal("nil replacement observer was accepted")
	}
	if err := s.save(observerJob(true)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PendingResultsForConversation(context.Background(), "parent"); !errors.Is(err, want) {
		t.Fatalf("observer error not preserved: %v", err)
	}
}
