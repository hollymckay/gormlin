package jobs

// outbox_signal.go covers queued result notifications.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// resultObservers are told that a job result entered the in-process outbox, so the deliverer runs when there is
// a result to deliver instead of re-reading every job file on a clock.
type resultObservers struct {
	mu   sync.Mutex
	next int
	list atomic.Pointer[[]resultObserver]
	// overflow is set when a finished job's result found the bounded queue full: it is owed but only a scan of
	// the retained jobs can queue it, which the next queued read does once a slot is free.
	overflow atomic.Bool
	// A failed deferred recovery or overflow refill owes a retry on the next delivery read.
	retry atomic.Bool
}

type resultObserver struct {
	id int
	fn func()
}

// ObserveQueuedResults registers fn to be told, after the job store's locks are released, that a finished job's
// result was queued for its parent. fn must only record the change and return. The returned stop removes it.
func (s *Store) ObserveQueuedResults(fn func()) (stop func()) {
	if s == nil || fn == nil {
		return func() {}
	}
	o := &s.queued
	o.mu.Lock()
	o.next++
	id := o.next
	var current []resultObserver
	if p := o.list.Load(); p != nil {
		current = *p
	}
	next := append(append(make([]resultObserver, 0, len(current)+1), current...), resultObserver{id: id, fn: fn})
	o.list.Store(&next)
	o.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			o.mu.Lock()
			defer o.mu.Unlock()
			var current []resultObserver
			if p := o.list.Load(); p != nil {
				current = *p
			}
			kept := make([]resultObserver, 0, len(current))
			for _, r := range current {
				if r.id != id {
					kept = append(kept, r)
				}
			}
			o.list.Store(&kept)
		})
	}
}

// resultQueued tells the observers; it is delivered as a mutation notice, after the store lock is released.
func (s *Store) resultQueued() {
	if p := s.queued.list.Load(); p != nil {
		for _, r := range *p {
			r.fn()
		}
	}
}

// QueuedJobResults is PendingJobResults without the recovery scan: the results already in the in-process
// outbox, oldest first. A finished job queues its own result when its file is written.
func (s *Store) QueuedJobResults(ctx context.Context, limit int) ([]seam.JobResultOutboxRecord, error) {
	rows, _, readErr, err := s.queuedJobResults(ctx, limit)
	return rows, errors.Join(err, readErr)
}

// QueuedJobResultsForDelivery returns a partial page even while a retained result is unreadable. retry
// requests another recovery pass for that row or one boot's deferred recovery could not read.
func (s *Store) QueuedJobResultsForDelivery(ctx context.Context, limit int) ([]seam.JobResultOutboxRecord, bool, error) {
	rows, retry, _, err := s.queuedJobResults(ctx, limit)
	return rows, s.queued.retry.Swap(false) || retry, err
}

func (s *Store) queuedJobResults(ctx context.Context, limit int) ([]seam.JobResultOutboxRecord, bool, error, error) {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return nil, false, nil, jobErr(seam.CodeJobInvalid, "job result limit is outside the bounded range")
	}
	if s.queued.overflow.Load() {
		_, failed, full, err := s.refillOutboxBounded(ctx, 0)
		if err != nil {
			return nil, false, nil, err
		}
		if failed > 0 {
			s.queued.retry.Store(true)
		}
		if !full {
			s.queued.overflow.Store(false)
		}
	}
	rows, retry, readErr := s.queuedRows(limit)
	return rows, retry, readErr, nil
}

// queuedRows is queuedRowsLocked under mu, with one DEBUG line (written after mu is released) naming the
// outbox sequences the rows were ordered by.
func (s *Store) queuedRows(limit int) ([]seam.JobResultOutboxRecord, bool, error) {
	s.mu.Lock()
	rows, retry, freed, readErr, notices := s.queuedRowsLocked(limit)
	var first, last uint64
	if len(rows) > 0 {
		first, last = s.outboxOrder.seq[rows[0].ResultID], s.outboxOrder.seq[rows[len(rows)-1].ResultID]
	}
	queued := len(s.outbox)
	s.mu.Unlock()
	flushMutationNotices(notices)
	if freed && s.queued.overflow.Load() {
		s.resultQueued() // removing the stale projection freed a slot for another job
	}
	if len(rows) > 0 {
		s.log.Debug("job result outbox read in queue order", "module", "jobs", "rows", len(rows), "queued", queued,
			"first_sequence", first, "last_sequence", last, "first_result_id", rows[0].ResultID)
	}
	return rows, retry, readErr
}

// outboxOrder numbers results in the order they entered the in-process outbox, so the deliverer hands a
// parent its child results in the order they were queued. A row's UpdatedAt is a wall clock (and, for a row
// rebuilt from its job file, the job's own time): it is for display, never for order.
type outboxOrder struct {
	next  uint64
	seq   map[seam.OpaqueID]uint64
	reads map[seam.OpaqueID]outboxReadStreak
}

// noteOutboxQueuedLocked gives a result that just entered s.outbox the next outbox sequence. The caller holds mu.
func (s *Store) noteOutboxQueuedLocked(id seam.OpaqueID) {
	o := &s.outboxOrder
	if o.seq == nil {
		o.seq = map[seam.OpaqueID]uint64{}
	}
	o.next++
	o.seq[id] = o.next
}

// RecoverJobResults settles ended holds and refills the queue despite individual failures.
// unreadable counts every failure that owes a retry at backoff.
func (s *Store) RecoverJobResults(ctx context.Context) (queued, unreadable int, err error) {
	_, failed, err := s.settleEndedHeldJobResults(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return 0, failed, err
		}
		s.log.Warn("held job result settlement incomplete", "module", "jobs", "failures", failed,
			"cause", fmt.Sprintf("%.256s", err), "effect", "retried at backoff; other results are refilled and delivered")
	}
	var st refillStats
	queued, unreadable, full, err := s.refillOutboxCounted(ctx, 0, &st)
	unreadable += failed
	if err != nil {
		return queued, unreadable, err
	}
	if full {
		s.queued.overflow.Store(true) // the queue filled first: a freed slot resumes the scan (queuedJobResults)
	}
	if reader, _ := s.resolutionDependencies(); reader != nil {
		for _, parent := range st.finalParents {
			if _, readErr := reader.ReadJobResultParentStatus(ctx, parent); readErr != nil {
				if ctx.Err() != nil {
					return queued, unreadable, ctx.Err()
				}
				unreadable++ // settling it when its parent ends needs this read; retried at backoff
				s.log.Debug("held job result parent status unreadable", "module", "jobs", "parent_conversation_id", parent.Conversation.ConversationID,
					"parent_operation_id", parent.OperationID, "cause", jobResultStatusCause(readErr), "effect", "retried at backoff")
			}
		}
	}
	if unreadable > 0 {
		return queued, unreadable, nil
	}
	// The executor logs the idle INFO once delivery leaves nothing armed (workexecution/job_results.go).
	s.log.Debug("job result recovery owes no read retry", "module", "jobs", "final_held", len(st.finalParents),
		"queued", queued, "retained", st.retained, "effect", "final holds wait for the operator in Jobs; archived-parent results are delivered when their chat comes back")
	return queued, 0, nil
}
