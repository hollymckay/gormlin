package dagcontrol

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type runEvidenceScan func(context.Context, int64, int) ([]seam.DAGRunSummary, bool, error)

type runEvidenceRefresh struct {
	ctx         context.Context
	scan        runEvidenceScan
	confirm     func(context.Context, seam.OpaqueID, int64) error
	refresh     func(context.Context, seam.OpaqueID) (RunEvidenceOutcome, error)
	await       runEvidenceAwait // nil: nothing to wait for before a sweep
	log         *slog.Logger
	wake        <-chan struct{}
	ready       <-chan struct{}
	failures    map[seam.OpaqueID]string
	scanFailure string     // the current discovery failure, logged once
	tally       sweepTally // this sweep's counts (run_evidence_wait.go)
	woken       string     // why this sweep runs
	retry       retry      // armed while a scan or a refresh failed: a failed read has no event of its own
	stopStarted time.Time
	stopSweeps  int
	stopWarned  bool
	stopCause   string // cause that owns the current consecutive-stop outage
}

// A sweep visits only runs with live or pending evidence; a
// finished run whose evidence was refreshed is not visited again until its
// record changes. A sweep runs once when the host is ready and then only when
// a run file is written or a worker's turn or result moves, so an idle
// application refreshes nothing. No file export blocks the
// execution/cancellation loop or enters its backoff. The source owner
// qualifies terminal/drained resources before exporting them.
func startRunEvidenceRefresh(ctx context.Context, scan runEvidenceScan, confirm func(context.Context, seam.OpaqueID, int64) error, refresh func(context.Context, seam.OpaqueID) (RunEvidenceOutcome, error), await runEvidenceAwait, log *slog.Logger, wake, ready <-chan struct{}) <-chan struct{} {
	if refresh == nil {
		return nil
	}
	done := make(chan struct{})
	runtime := &runEvidenceRefresh{ctx: ctx, scan: scan, confirm: confirm, refresh: refresh, await: await, log: log, wake: wake, ready: ready,
		failures: make(map[seam.OpaqueID]string)}
	go func() { defer close(done); runtime.loop() }()
	return done
}

func (r *runEvidenceRefresh) loop() {
	if r.ready != nil {
		select {
		case <-r.ctx.Done():
			return
		case <-r.ready:
		}
	}
	r.log.Info("Jobs run evidence refresh started", "receipt", true, "source", "run_artifacts", "mode", "event-driven", "runs_per_scan", runEvidencePerScan,
		"wakes_on", "run file written, worker turn lifecycle frame, child result captured, conversation unarchived, failed refresh retry due",
		"catch_up", "one sweep when the host is published")
	defer r.log.Info("Jobs run evidence refresh stopped", "source", "run_artifacts")
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	reason := "catch_up"
	for {
		if r.ctx.Err() != nil {
			return
		}
		if !r.awaitSources() {
			return
		}
		r.woken = reason
		r.log.Debug("Jobs run evidence sweep", "source", "run_artifacts", "woken_by", reason)
		if r.sweep() {
			r.retry = retry{}
		} else {
			r.retry.arm()
		}
		var due <-chan time.Time
		if !r.retry.until.IsZero() {
			timer.Reset(max(time.Until(r.retry.until), 0))
			due = timer.C
		}
		select {
		case <-r.ctx.Done():
			return
		case <-r.wake:
			reason = "change"
		case <-due:
			r.retry.until, reason = time.Time{}, "retry_due"
		}
		timer.Stop()
	}
}

// sweep refreshes every run whose evidence may have moved, page by page, and reports whether every scan and
// refresh succeeded.
func (r *runEvidenceRefresh) sweep() bool {
	defer r.logSweep(time.Now())
	r.tally = sweepTally{}
	var cursor int64
	ok := true
	for {
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		runs, more, err := r.scan(ctx, cursor, runEvidencePerScan)
		cancel()
		if err != nil {
			if reason := causeKey(err); r.ctx.Err() == nil && reason != r.scanFailure {
				r.log.Warn("Jobs run evidence discovery incomplete", "source", "run_artifacts", causeAttr(err), "effect", "run evidence stale; retried at backoff")
				r.scanFailure = reason
			}
			return false
		}
		if r.scanFailure != "" {
			r.log.Info("Jobs run evidence discovery recovered", "source", "run_artifacts")
			r.scanFailure = ""
		}
		for _, run := range runs {
			if r.ctx.Err() != nil {
				return true
			}
			r.tally.considered++
			ctx, cancel := context.WithTimeout(r.ctx, runEvidenceBudget)
			refreshed := r.observe(ctx, run.RunID, run.Revision)
			cancel()
			if r.ctx.Err() != nil {
				return true
			}
			if !refreshed {
				r.tally.failed++
			}
			ok = ok && refreshed
		}
		if !more || len(runs) == 0 {
			r.tally.complete = true
			return ok
		}
		cursor = runs[len(runs)-1].Sequence
	}
}

// observe refreshes one run's evidence, counts what it did, and reports whether it succeeded.
func (r *runEvidenceRefresh) observe(ctx context.Context, run seam.OpaqueID, revision int64) bool {
	began := time.Now()
	outcome, err := r.refresh(ctx, run)
	if err == nil {
		r.tally.count(outcome)
		if outcome.Pending == "" && (outcome.Unchanged || outcome.Recorded) {
			err = r.confirm(ctx, run, revision)
		}
	}
	// Context failures are accumulated once by the sweep owner, so a large sweep cannot multiply one outage by run.
	if isEvidenceContextFailure(err) {
		cause := evidenceContextCause(err)
		deadline := "none"
		if at, ok := ctx.Deadline(); ok {
			deadline = at.UTC().Format(time.RFC3339Nano)
		}
		stopping := r.ctx.Err() != nil
		r.log.Debug("run evidence refresh stopped", "source", "run_artifacts", "run_id", run, "cause", cause,
			"jobs_not_reached", outcome.JobsNotReached, "deadline", deadline, "service_stopping", stopping)
		if stopping {
			return false
		}
		r.tally.stoppedRuns++
		if outcome.JobsNotReached < 0 {
			r.tally.jobsNotReached, r.tally.jobsNotReachedUnknown = -1, true
		} else if !r.tally.jobsNotReachedUnknown {
			r.tally.jobsNotReached += outcome.JobsNotReached
		}
		r.tally.addStopCause(cause)
		return false
	}
	prior := r.failures[run]
	if err == nil {
		if prior != "" {
			r.log.Info("Jobs run evidence refresh recovered", "run_id", run, "source", "run_artifacts")
			delete(r.failures, run)
		}
		return true
	}
	reason := causeKey(err)
	if reason != prior {
		r.log.Warn("Jobs run evidence refresh incomplete", "run_id", run, "source", "run_artifacts", causeAttr(err), "elapsed_ms", time.Since(began).Milliseconds(), "effect", "run evidence stale; retried at backoff")
	}
	if len(r.failures) >= 4096 {
		clear(r.failures)
	}
	r.failures[run] = reason
	return false
}

func evidenceContextCause(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "context.deadline_exceeded"
	}
	return "context.canceled"
}

func isEvidenceContextFailure(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
