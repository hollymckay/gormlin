package jobs

// outbox_signal_rows.go covers outbox row validation.

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// queuedRowsLocked revalidates and returns the pending and held outbox rows in outbox sequence order. The
// caller holds mu.
func (s *Store) queuedRowsLocked(limit int) (pending []seam.JobResultOutboxRecord, retry, freed bool, readErr error, notices []func()) {
	readAt := now()
	if s.outboxOrder.reads == nil {
		s.outboxOrder.reads = make(map[seam.OpaqueID]outboxReadStreak)
	}
	for id := range s.outboxOrder.reads {
		if _, queued := s.outbox[id]; !queued {
			delete(s.outboxOrder.reads, id)
		}
	}
	for id := range s.outboxOrder.seq {
		if _, queued := s.outbox[id]; !queued {
			delete(s.outboxOrder.seq, id) // left the outbox (delivered, held, archived)
		}
	}
	for id, r := range s.outbox {
		target := r.Result.Source
		_, current, err := s.retainedOutboxRow(*r)
		if errors.Is(err, errStaleOutboxRow) {
			// Only the in-process projection is stale. Don't edit the retained
			// result, receipt, or delivery state using disproven evidence. The
			// Jobs view still reads the original; recovery reconciles the
			// authoritative retained result.
			delete(s.outbox, id)
			delete(s.outboxOrder.seq, id)
			delete(s.outboxOrder.reads, id)
			if s.outboxByJob[target] == id {
				delete(s.outboxByJob, target)
			}
			freed, retry = true, true
			notices = append(notices, func() {
				s.log.Error("stale job result outbox row isolated", "job_id", target.JobID,
					"job_attempt_id", target.JobAttemptID, "result_id", id, "cause", err.Error(),
					"effect", "stale queue row removed; retained job evidence unchanged")
			})
			continue
		}
		if err != nil {
			retry = true
			if readErr == nil {
				readErr = err
			}
			level, failures := s.noteUnreadableOutboxRowLocked(id, readAt)
			notices = append(notices, func() {
				s.log.Log(context.Background(), level, "job result outbox row unreadable", "job_id", target.JobID,
					"job_attempt_id", target.JobAttemptID, "result_id", id, "cause", err.Error(), "failures", failures,
					"effect", "this row waits for retry; other job results remain deliverable")
			})
			continue
		}
		if deliverySettled(&current) {
			// A settled result is never offered again.
			s.dropQueuedResultLocked(id, target)
			freed = true
			continue
		}
		if streak, ok := s.outboxOrder.reads[id]; ok {
			delete(s.outboxOrder.reads, id)
			notices = append(notices, func() {
				s.log.Info("job result outbox row recovered", "job_id", target.JobID, "result_id", id, "failures", streak.failures)
			})
		}
		*r = current
		if current.State == seam.JobResultPending || current.State == seam.JobResultHeld {
			pending = append(pending, current)
		}
	}
	seq := s.outboxOrder.seq
	sort.Slice(pending, func(i, j int) bool {
		if a, b := seq[pending[i].ResultID], seq[pending[j].ResultID]; a != b {
			return a < b
		}
		return pending[i].ResultID < pending[j].ResultID
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	return pending, retry, freed, readErr, notices
}

type outboxReadStreak struct {
	since    time.Time
	failures int
	warned   bool
}

// A read error is not proof that the retained result was replaced. Track a
// row's consecutive failures, regardless of error text, without retiring it.
func (s *Store) noteUnreadableOutboxRowLocked(id seam.OpaqueID, at time.Time) (slog.Level, int) {
	streak := s.outboxOrder.reads[id]
	if streak.failures == 0 {
		streak.since = at
	}
	streak.failures++
	level := slog.LevelInfo
	if !streak.warned && (streak.failures >= 3 || at.Sub(streak.since) >= 30*time.Second) {
		streak.warned = true
		level = slog.LevelWarn
	}
	s.outboxOrder.reads[id] = streak
	return level, streak.failures
}
