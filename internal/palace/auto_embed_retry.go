package palace

// auto_embed_retry.go — Gormlin-native (Prime ruling R2, 2026-12-01; brief
// FAILURE: "embedding provider down during a save -> save succeeds, neighbor
// update pending and lands later, logged"). Before this a failed automatic
// embedding job stayed "failed" for good: runAuto only picks "queued" jobs.
// Now a retryable failure arms one retry timer per database with backoff
// (30 s, 1 m, 2 m, 5 m, 10 m, then every 10 m); when it fires, every retryable
// failed job of that database is re-queued and the worker woken, so the vector
// lands on its own once the embedder is back, and the similarity write hook
// then updates the neighbor lists. An input that is too long fails the same
// way every time and stays failed. Open re-arms the retry for any database
// that still holds retryable failures.
//
// Log levels (Jeff 2026-12-01 14:22/14:27 PT): the outage, while saves land
// and neighbor updates wait, is ONE WARN ("about to break"); each retry is an
// INFO receipt; after autoEmbedRetryGiveUp of failures the retries stop and
// that is ONE ERROR naming the cause and outstanding jobs across databases
// ("broke": those updates are stuck until
// the embedder answers a later embedding or the host restarts); the first
// success afterwards is one INFO "recovered" line and re-queues the stuck jobs.
// Re-arming at Open for jobs that failed in an earlier process is INFO: nothing
// has failed in this process yet, and the embedder may well be up (review of
// 8eb4d84e9, D2). The WARN comes with the first failure this process observes, across all
// databases. A successful automatic embedding ends that shared streak.

import (
	"context"
	"log/slog"
	"time"
)

// autoEmbedRetryBackoff is the delay before each retry; the last one repeats.
var autoEmbedRetryBackoff = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// autoEmbedRetryGiveUp is how long one outage is retried before giving up.
var autoEmbedRetryGiveUp = 2 * time.Hour

type autoEmbedRetry struct {
	attempt int
	timer   *time.Timer
	since   time.Time // first failure of this outage; zero when none
	cause   string
	gaveUp  bool
}

func autoEmbedRetryable(job autoEmbedJob) bool {
	return job.State == "failed" && job.Cause != embeddingInputTooLongCause
}

func hasRetryableAutoEmbeds(engine *snapshotData) bool {
	for _, job := range engine.AutoEmbeds {
		if autoEmbedRetryable(job) {
			return true
		}
	}
	return false
}

func (s *IndexService) autoRetryLog(level slog.Level, outcome string, args ...any) {
	if s.store == nil || s.store.log == nil {
		return
	}
	args = append([]any{"module", "palace", "receipt", true, "outcome", outcome}, args...)
	s.store.log.Log(context.Background(), level, "palace automatic embedding retry", args...)
}

// scheduleAutoRetry arms the database's retry timer unless one is armed or
// this outage was given up. observed is false only for the re-arm at Open.
func (s *IndexService) scheduleAutoRetry(database, cause string, observed bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.autoRetry == nil {
		s.autoRetry = map[string]*autoEmbedRetry{}
	}
	r := s.autoRetry[database]
	if r == nil {
		r = &autoEmbedRetry{}
		s.autoRetry[database] = r
	}
	now := time.Now()
	if r.gaveUp || r.timer != nil {
		// A retry is already armed (perhaps the INFO re-arm at Open): the first
		// failure this process observes still raises the outage's one WARN.
		observed = observed && !r.gaveUp
		warn := observed && !s.autoRetryWarned
		if observed {
			s.autoRetryWarned, r.cause = true, cause
		}
		attempt, outage := r.attempt, now.Sub(r.since)
		s.mu.Unlock()
		if observed {
			level := slog.LevelInfo
			if warn {
				level = slog.LevelWarn
			}
			s.autoRetryLog(level, "failing", "action", "auto_embed_retry_scheduled", "database", database, "attempt", attempt,
				"outage_ms", outage.Milliseconds(), "cause", cause,
				"effect", "saved memories are kept; their vectors and similarity neighbors are pending until the embedder answers")
		}
		return
	}
	if r.since.IsZero() {
		r.since = now
	}
	r.cause = cause
	outage := now.Sub(r.since)
	if outage >= autoEmbedRetryGiveUp {
		r.gaveUp = true
		attempts := r.attempt
		var affected map[string]int
		if !s.autoRetryErrored {
			s.autoRetryErrored = true
			affected = make(map[string]int, len(s.autoRetry))
			for db, retry := range s.autoRetry {
				if !retry.since.IsZero() {
					affected[db] = 0
				}
			}
			// A worker can have persisted a failed job but not yet armed
			// its retry. Include active databases in the snapshot too.
			for db := range s.autoActive {
				affected[db] = 0
			}
		}
		s.mu.Unlock()
		s.reportAutoGiveUp(database, cause, attempts, outage, affected)
		return
	}
	delay := autoEmbedRetryBackoff[min(r.attempt, len(autoEmbedRetryBackoff)-1)]
	r.attempt++
	attempt, warn := r.attempt, observed && !s.autoRetryWarned
	s.autoRetryWarned = s.autoRetryWarned || observed
	r.timer = time.AfterFunc(delay, func() { s.fireAutoRetry(database) })
	s.mu.Unlock()
	level := slog.LevelInfo
	if warn {
		level = slog.LevelWarn // once per outage, at the first failure observed
	}
	s.autoRetryLog(level, "scheduled", "action", "auto_embed_retry_scheduled", "database", database, "attempt", attempt,
		"retry_in_ms", delay.Milliseconds(), "outage_ms", outage.Milliseconds(), "cause", cause,
		"effect", "saved memories are kept; their vectors and similarity neighbors are pending until the embedder answers")
}

// resetAutoRetry ends an outage after a successful automatic embedding: one
// INFO recovered line, and the failed jobs are re-queued at once.
func (s *IndexService) resetAutoRetry(database string) {
	s.mu.Lock()
	warned := s.autoRetryWarned
	s.autoRetryWarned, s.autoRetryErrored = false, false
	r := s.autoRetry[database]
	if r == nil || r.since.IsZero() {
		s.mu.Unlock()
		if warned {
			// A success in a database without failed jobs still proves the
			// shared embedder is reachable again.
			s.autoRetryLog(slog.LevelInfo, "recovered", "action", "auto_embed_retry", "database", database, "had_warned", true)
		}
		return
	}
	attempts, outage, cause, gaveUp := r.attempt, time.Since(r.since), r.cause, r.gaveUp
	*r = autoEmbedRetry{timer: r.timer}
	s.mu.Unlock()
	s.autoRetryLog(slog.LevelInfo, "recovered", "action", "auto_embed_retry", "database", database, "attempts", attempts,
		"outage_ms", outage.Milliseconds(), "last_cause", cause, "had_warned", warned, "had_given_up", gaveUp)
	if requeued, err := s.requeueFailedAuto(database); err != nil {
		s.indexDiagnostic("error", "", database, "auto_retry_requeue_failed", "snapshot_save_failed")
		// The jobs are still failed because that requeue did not save. Arm the
		// retry again, or they wait for the next failure, a success or a
		// restart, and nothing says retries stopped (gormlin_bugs:579).
		s.scheduleAutoRetry(database, cause, false)
	} else if requeued > 0 {
		s.autoRetryLog(slog.LevelInfo, "requeued", "action", "auto_embed_retry", "database", database, "requeued", requeued)
	}
}

func (s *IndexService) fireAutoRetry(database string) {
	s.mu.Lock()
	cause := ""
	if r := s.autoRetry[database]; r != nil {
		r.timer, cause = nil, r.cause
	}
	closed := s.closed
	s.mu.Unlock()
	if closed || s.ctx.Err() != nil {
		return
	}
	requeued, err := s.requeueFailedAuto(database)
	if err != nil {
		s.indexDiagnostic("error", "", database, "auto_retry_requeue_failed", "snapshot_save_failed")
		// This tick armed nothing, so a failed requeue would stop retries until
		// the next failure, a success or a restart. Arm the same timer again.
		if cause == "" {
			cause = "requeue_failed"
		}
		s.scheduleAutoRetry(database, cause, false)
		return
	}
	s.autoRetryLog(slog.LevelInfo, "requeued", "action", "auto_embed_retry", "database", database, "requeued", requeued)
	if requeued > 0 {
		s.wakeAuto(database)
	}
}

// reportAutoGiveUp keeps the per-database receipt at INFO. Only the first
// give-up in this outage owns the ERROR, with the outstanding jobs in every
// affected database at the time of the snapshot. Never hold s.mu while
// reading Store snapshots (the Store lock comes first when both are needed).
func (s *IndexService) reportAutoGiveUp(database, cause string, attempts int, outage time.Duration, affected map[string]int) {
	const effect = "automatic embeddings of saved memories stay failed and their similarity neighbors stale; the next successful embedding or a restart retries them"
	stuck := s.countOutstandingAuto(database)
	if affected != nil {
		for db := range affected {
			if db == database {
				affected[db] = stuck
				continue
			}
			if n := s.countOutstandingAuto(db); n != 0 {
				affected[db] = n
			} else {
				delete(affected, db)
			}
		}
		s.autoRetryLog(slog.LevelError, "gave_up", "action", "auto_embed_retry", "database", database, "cause", cause,
			"stuck_jobs", stuck, "stuck_by_database", affected, "attempts", attempts, "outage_ms", outage.Milliseconds(), "effect", effect)
	}
	s.autoRetryLog(slog.LevelInfo, "gave_up", "action", "auto_embed_retry", "database", database, "cause", cause,
		"stuck_jobs", stuck, "attempts", attempts, "outage_ms", outage.Milliseconds(), "effect", effect)
}

// The database may be partway through a just-requeued batch. Those queued
// jobs still lack current vectors, so count them along with retryable failed
// jobs. A count of -1 says the database could not be read, not that it is clear.
func (s *IndexService) countOutstandingAuto(database string) int {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	engine, err := s.store.readExistingEngineLocked(database)
	if err != nil {
		return -1
	}
	n := 0
	for _, job := range engine.AutoEmbeds {
		if job.State == "queued" || autoEmbedRetryable(job) {
			n++
		}
	}
	return n
}

// stopAutoRetries stops every armed retry timer; Close calls it (through
// detachAuto) so no timer outlives the service.
func (s *IndexService) stopAutoRetries() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.autoRetry {
		if r != nil && r.timer != nil {
			r.timer.Stop()
			r.timer = nil
		}
	}
}

// requeueFailedAuto moves every retryable failed job back to queued.
func (s *IndexService) requeueFailedAuto(database string) (int, error) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	engine, err := s.store.readExistingEngineLocked(database)
	if err != nil {
		return 0, err
	}
	var c *engineCOW
	requeued := make([]int64, 0)
	for id, job := range engine.AutoEmbeds {
		if !autoEmbedRetryable(job) {
			continue
		}
		if c == nil {
			c = s.store.shareLocked("auto_embed_requeue", database, engine)
		}
		job.State, job.Cause = "queued", ""
		c.autoEmbeds()[id] = job
		requeued = append(requeued, id)
	}
	if c == nil {
		return 0, nil
	}
	s.store.engines[database] = c.next
	if _, err := s.store.saveStateLocked(database, frameKindAutoEmbed, engine, stateTouch{autoEmbeds: requeued}); err != nil {
		delete(s.store.engines, database)
		return 0, err
	}
	return len(requeued), nil
}
