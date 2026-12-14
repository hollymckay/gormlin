package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type refillReentrySink struct {
	store   *Store
	entered atomic.Bool
	err     chan error
}

func (sink *refillReentrySink) Changed(_ seam.StateTopic, _ string, _ int64) {
	if sink.entered.CompareAndSwap(false, true) {
		_, err := sink.store.PendingJobResults(context.Background(), 10)
		sink.err <- err
	}
}

func TestOutboxRefillNotificationCanReenterRefill(t *testing.T) {
	s, h := observerFixture(t)
	if err := s.save(observerJob(true)); err != nil {
		t.Fatal(err)
	}
	sink := &refillReentrySink{store: s, err: make(chan error, 1)}
	h.Jobs.SetStateChangeSink(sink)
	observerFinish(t, func() error {
		_, err := s.RebuildOutbox(context.Background(), func(context.Context, seam.OpaqueID, string, time.Time) (bool, error) { return false, nil })
		return err
	})
	if !sink.entered.Load() {
		t.Fatal("refill did not notify")
	}
	if err := <-sink.err; err != nil {
		t.Fatal(err)
	}
}
