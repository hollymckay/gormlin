package dagcontrol

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	runsPerScan        = 25
	admissionsPerScan  = 2
	runEvidencePerScan = 25
	runEvidenceBudget  = 10 * time.Second
)

// tick is one pass over a page of runs: admissions are recovered, results are
// reconciled and dependents are admitted (two per pass, as pacing). A pass that leaves more pages, or that
// used its admissions, owes itself another pass at once; a sweep that ends after a change arrived during it
// starts again, since its earlier pages were read before the change.
//
// The pass ends in one dag.pass unit event: counts of runs passed, held and settled, the time spent in
// each stage summed over the page, and why another pass follows. A run's hold is a count here; the hold's
// first occurrence is still reported once by hold (service.go), so a run retried at backoff does not
// write a problem every pass.
func (s *Service) tick(wokenBy string) {
	pass, unit := diag.StartUnit(s.ctx, s.cfg.Logger, diag.UnitSpec{Kind: unitDAGPass, Module: seam.ModuleDAG})
	defer unit.End(nil) // the pass returns nothing; its outcome is set below
	s.recoverPendingCancel()
	s.tellNewMains()
	if s.cursor == 0 {
		s.sweepGen = s.book.generation()
		s.mergeWakeSeen = false
	}
	after := s.cursor
	unit.Set("cursor", after)
	unit.Set("woken_by", wokenBy)
	stopScan := unit.Stage("scan")
	runs, more, scanErr := s.cfg.Store.ScanRecoveryRuns(pass, after, runsPerScan)
	stopScan()
	if scanErr != nil {
		s.settleScanFailure(unit, scanErr)
		return
	}
	s.book.disarmScanRetry()
	s.scanFailing.Recover(s.cfg.Logger, "scan", "DAG discovery recovered")
	unit.Count("runs_scanned", int64(len(runs)))
	remaining, paced, cancelled := admissionsPerScan, false, false
	var ran runResult
	defer func() { settlePass(unit, remaining, ran, cancelled) }()
	for _, run := range runs {
		if s.ctx.Err() != nil {
			unit.Set("cancelled_at", "before_run")
			cancelled = true
			return
		}
		if run.State == "running" {
			s.startQueuedRetries(run.RunID)
		}
		if s.skipSettledRun(run) {
			unit.Count("runs_settled_skipped", 1)
			continue
		}
		var one runResult
		remaining, paced, one = s.passRun(pass, run, remaining, paced)
		ran.interrupted = ran.interrupted || one.interrupted
		ran.unconfirmed = ran.unconfirmed || one.unconfirmed
	}
	s.goalHeld.Store(s.cfg.Store.HasGoalHeldWork())
	if s.ctx.Err() != nil {
		// The service closed during the last run, the goal-held read or after them: the cursor stays and no
		// pass is scheduled, so the next start passes this page again.
		unit.Set("cancelled_at", "after_runs")
		cancelled = true
		return
	}
	switch {
	case paced:
		unit.Set("next", "admission_pacing")
		s.signal("admission_pacing", false) // the same page again, with fresh admissions
	case more && len(runs) > 0:
		s.cursor = runs[len(runs)-1].Sequence
		unit.Set("next", "next_page")
		s.signal("next_page", false)
	default:
		s.cursor = 0
		s.mergeWakeOwed.Store(s.mergeWakeSeen)
		unit.Set("next", "sweep_end")
		if s.book.generation() != s.sweepGen {
			unit.Set("next", "changed_during_sweep")
			s.signal("changed_during_sweep", false)
		}
	}
}

// skipSettledRun closes a prior warning only after a finished record has
// already survived one successful pass and remained unchanged.
func (s *Service) skipSettledRun(run seam.DAGRunSummary) bool {
	if !s.settledRun(run) {
		return false
	}
	s.endHold(run.RunID, "run_ended")
	return true
}

// runResult is what one run's part of a pass leaves the pass event: the service closed under its store
// calls, or a store write in it could not be confirmed.
type runResult struct{ interrupted, unconfirmed bool }

// settlePass names how a pass that read its page ended. The store's own writes are reported where they
// are made (internal/dag); the pass vouches only that it read the page and, where it admitted or released
// work, that the store confirmed those writes. A pass the service closed under ends cancelled, never
// completed; a run whose store call was cut short, or whose write the store could not confirm, leaves the
// effect unknown, and an unconfirmed write the outcome unknown too.
func settlePass(unit *diag.Unit, remaining int, ran runResult, cancelled bool) {
	unit.Count("admissions_left", int64(remaining))
	switch {
	case ran.interrupted || ran.unconfirmed:
		unit.SetEffect(seam.EffectUnknown)
	case remaining < admissionsPerScan:
		unit.SetEffect(seam.EffectCommitted)
	default:
		unit.SetEffect(seam.EffectObserved)
	}
	if ran.unconfirmed {
		unit.Set("store_write", "unconfirmed")
	}
	switch {
	case ran.interrupted || cancelled:
		unit.SetOutcome(seam.UnitOutcomeCancelled)
	case ran.unconfirmed:
		unit.SetOutcome(seam.UnitOutcomeUnknown)
	}
}

// settleScanFailure ends a pass whose scan failed. Only the service's own cancellation reaching the scan
// is a cancelled pass; any other error is a discovery failure, even while the service closes, and keeps
// its cause: held, retried at backoff, its episode reported once.
func (s *Service) settleScanFailure(unit *diag.Unit, scanErr error) {
	if s.ctx.Err() != nil && (errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded)) {
		// The service closed during the scan: nothing was read or advanced.
		unit.SetOutcome(seam.UnitOutcomeCancelled)
		unit.SetEffect(seam.EffectNone)
		unit.Set("cancelled_at", "scan")
		return
	}
	s.scanFailing.Fail(s.cfg.Logger, slog.LevelWarn, "scan", causeKey(scanErr), "DAG discovery unavailable", causeAttr(scanErr), "effect", "no runs are advanced until the scan recovers; retried at backoff")
	s.book.armScanRetry()
	// Held, not failed: the scan is retried at backoff and its episode is reported once above.
	unit.SetOutcome(seam.UnitOutcomeHeld)
	unit.SetEffect(seam.EffectNone)
	unit.SetCause(causeOf(scanErr))
	unit.Set("held_at", "scan")
	if s.ctx.Err() != nil {
		unit.Set("closing", true)
	}
}

// passRun is one run's part of a pass. pass carries the pass unit, so work the store starts from it is a
// child of the pass. Stage times accumulate on the pass unit; a failed stage holds the run (recordRun).
func (s *Service) passRun(pass context.Context, run seam.DAGRunSummary, remaining int, paced bool) (int, bool, runResult) {
	unit := diag.UnitFrom(pass)
	// Stop delivery is not part of this pass: it runs on its own goroutines (cancel_deliver.go),
	// so a slow run ahead of this one never delays it.
	started := time.Now()
	ctx, cancel := context.WithTimeout(pass, runPassBudget)
	timed := func(stage string, f func() error) error {
		stop := unit.Stage(stage)
		defer stop()
		return f()
	}
	// Reconcile owns admission recovery and can still save other children's
	// terminal observations when a start is busy.
	stage := "source_reconcile"
	err := timed(stage, func() error { return s.cfg.Store.Reconcile(ctx, run.RunID) })
	state := s.holds[run.RunID]
	if err == nil && !time.Now().Before(state.until) {
		// Work held for its goal starts at once, outside the admission pacing below.
		stage = "goal_release"
		err = timed(stage, func() error { _, e := s.cfg.Store.ReleaseGoalHeld(ctx, run.RunID); return e })
	}
	if err == nil && !time.Now().Before(state.until) {
		if remaining == 0 {
			paced = true // this run may have dependents ready; they are admitted on the next pass
		} else {
			// A task waiting out a transient provider failure whose wait is over is started again here, in the
			// same admission pacing; a refused start is that task's own next wait, never the run's hold.
			var n int
			var left bool
			stage = "transient_retry"
			err = timed(stage, func() (e error) { n, left, e = s.cfg.Store.RetryTransientWaits(ctx, run.RunID, remaining); return e })
			remaining -= n
			unit.Count("transient_retries_started", int64(n))
			paced = paced || left
			if err == nil && remaining > 0 {
				stage = "dependency_admission"
				err = timed(stage, func() (e error) { n, e = s.cfg.Store.Advance(ctx, run.RunID, remaining); return e })
				remaining -= n
				unit.Count("dependencies_admitted", int64(n))
			}
			paced = paced || remaining == 0
		}
	}
	cancel()
	if run.State == "held" || run.State == "running" || run.State == "pending" {
		wakeCtx, finishWake := context.WithTimeout(pass, runPassBudget)
		s.deliverMergeConflictWakes(wakeCtx, run.RunID)
		finishWake()
	}
	s.deliverParentNotices(pass, run.RunID)
	return remaining, paced, s.recordRun(unit, run, stage, err, started, !time.Now().Before(state.until))
}

// recordRun counts one run's part of a pass. A run whose store calls the service closed under is neither
// passed nor held. A held run whose failed stage was a store write that could not be confirmed is also
// counted under runs_write_unconfirmed, so the pass event cannot read as observed. A clean pass before
// the backoff is due may skip the failed stage, so only a due pass recovers an active run's hold.
func (s *Service) recordRun(unit *diag.Unit, run seam.DAGRunSummary, stage string, err error, started time.Time, due bool) runResult {
	if err != nil && !s.settledRun(run) {
		// The current summary supersedes any settlement remembered for an older
		// revision or a run that has reopened. Do this before hold-capacity
		// eviction can mistake that stale entry for a settled run.
		delete(s.settled, run.RunID)
	}
	if err != nil && !s.holdRun(run, stage, err, time.Since(started)) {
		unit.Count("runs_interrupted", 1)
		unit.Count("runs_interrupted."+stage, 1)
		return runResult{interrupted: true}
	}
	unit.Count("runs_passed", 1)
	if err == nil {
		s.noteSettled(run)
		if finishedRun(run.State) {
			s.endHold(run.RunID, "run_ended")
		} else if due {
			s.recoverHold(run.RunID)
		}
		return runResult{}
	}
	unit.Count("runs_held", 1) // counted only once hold recorded it
	unit.Count("runs_held."+stage, 1)
	if !unconfirmedWrite(err) {
		return runResult{}
	}
	unit.Count("runs_write_unconfirmed", 1)
	unit.Count("runs_write_unconfirmed."+stage, 1)
	return runResult{unconfirmed: true}
}

// releaseHolds retries held runs now after a control change while keeping the
// outage episode open until a pass confirms recovery.
func (s *Service) releaseHolds() {
	if n := len(s.holds); n > 0 {
		for run, hold := range s.holds {
			hold.until = time.Time{}
			s.holds[run] = hold
		}
		s.cfg.Logger.Debug("held DAG runs released for this pass", "held", n, "effect", "runs retry now; outage episodes remain open until a successful pass")
	}
}

// nextDue is the earliest time a held run's backoff, or an armed retry, is due. A run parked on a missing
// conversation is not counted. Zero when nothing is armed, so an idle service has no timer.
func (s *Service) nextDue() time.Time {
	at := s.book.nextRetry()
	for _, h := range s.holds {
		if h.parked || !h.until.After(s.firedThrough) {
			continue
		}
		if at.IsZero() || h.until.Before(at) {
			at = h.until
		}
	}
	for _, r := range s.noticesOwed {
		if r.until.After(s.firedThrough) && (at.IsZero() || r.until.Before(at)) {
			at = r.until
		}
	}
	return at
}
