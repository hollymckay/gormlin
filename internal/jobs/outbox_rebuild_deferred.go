package jobs

import (
	"context"
	"time"
)

// RebuildOutbox runs one bounded recovery pass. Pre-queue publications are
// imported once. Ordinary enrollments need no transcript lookup.
func (s *Store) RebuildOutbox(ctx context.Context) (int, error) {
	return s.refillOutbox(ctx)
}

// OutboxRecovery is what one RecoverOutbox pass did.
type OutboxRecovery struct {
	Retained int // command result recovery candidates listed
	Examined int // jobs looked at this pass (bounded by maxRebuildExamined)
	Queued   int // results put in the delivery queue
	Elapsed  time.Duration
}

// RecoverOutbox is the bounded pass boot runs: examine up to maxRebuildExamined
// recovery candidates. Queue unsettled results, except final holds. An enrolled
// result with a publication only needs a read for the pre-queue inbox import.
//
// It may run at any time after boot, concurrently with the delivery pump. A job is queued at most once (the
// queue is keyed by job under the store lock, and the per-job claim keeps two passes off the same job), and
// a result that finishes meanwhile queues itself when its file is written. A pass that queues rows tells
// the queued-result observers, because the pump may already have taken its catch-up pass and would
// otherwise not look at the queue again until something else woke it. A failure is logged with its cause;
// the pump's own recovery pass (RecoverJobResults) is unaffected and retries.
func (s *Store) RecoverOutbox(ctx context.Context) (OutboxRecovery, error) {
	start := time.Now()
	var st refillStats
	queued, unreadable, _, err := s.refillOutboxCounted(ctx, maxRebuildExamined, &st, false)
	out := OutboxRecovery{Retained: st.retained, Examined: st.examined, Queued: queued, Elapsed: time.Since(start)}
	if unreadable > 0 {
		// The executor's catch-up skipped the rows this pass claimed: owe it the recovery retry, through the
		// same queued-result signal, or a result waits for an unrelated trigger.
		s.queued.retry.Store(true)
	}
	if queued > 0 || unreadable > 0 {
		s.resultQueued()
	}
	switch {
	case err == nil:
		s.log.Info("job result rebuild complete", "module", "jobs", "source", "recovery_envelopes", "retained", out.Retained, "examined", out.Examined, "queued", out.Queued,
			"unreadable", unreadable, "elapsed_ms", out.Elapsed.Milliseconds())
	case ctx != nil && ctx.Err() != nil:
		s.log.Info("job result rebuild stopped", "module", "jobs", "examined", out.Examined, "queued", out.Queued,
			"elapsed_ms", out.Elapsed.Milliseconds(), "cause", err.Error(),
			"effect", "the delivery pump's own recovery pass covers what was not examined")
	default:
		s.log.Warn("job result rebuild failed", "module", "jobs", "examined", out.Examined, "queued", out.Queued,
			"elapsed_ms", out.Elapsed.Milliseconds(), "cause", err.Error(),
			"effect", "results owed from before this start are queued by the delivery pump's recovery pass instead")
	}
	return out, err
}
