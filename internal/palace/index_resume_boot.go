package palace

import (
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A stop already accepted by the prior owner is not an invitation to resume.
// Other live states were interrupted by owner loss and remain resumable.
func markIndexOwnerLost(run *indexRun) {
	if run.State == indexStateStopping {
		run.State, run.LastError = indexStateStopped, "The previous owner ended after Stop was requested."
	} else {
		run.State, run.LastError = indexStateInterrupted, "The previous index owner ended before this run settled."
	}
	run.UpdatedAt = indexNow()
}

// RecoverAtBoot settles every run a previous owner left live, resumes the latest
// interrupted run of each database and wakes automatic embedding for queued saves.
// NewIndexService runs it before returning; NewIndexServiceDeferred leaves it to
// the caller, which runs it after the first window is published. One line says how
// long each part took.
func (s *IndexService) RecoverAtBoot() {
	if s == nil || s.store == nil {
		return
	}
	started := time.Now()
	s.reconcileOwnerLoss()
	reconciled := time.Now()
	s.resumeInterrupted()
	resumed := time.Now()
	s.registerAuto()
	s.store.semanticDiagnostic("info", "palace index boot recovery done", "action", "index", "databases", len(s.catalogNames()),
		"reconcile_ms", reconciled.Sub(started).Milliseconds(), "resume_ms", resumed.Sub(reconciled).Milliseconds(),
		"auto_scan_ms", time.Since(resumed).Milliseconds(), "elapsed_ms", time.Since(started).Milliseconds())
}

// catalogNames is the catalogued databases in name order, read under the store lock.
func (s *IndexService) catalogNames() []string {
	s.store.mu.RLock()
	defer s.store.mu.RUnlock()
	names := make([]string, 0, len(s.store.catalog))
	for database := range s.store.catalog {
		names = append(names, database)
	}
	sort.Strings(names)
	return names
}

// reconcileOwnerLoss settles every run a previous owner left live. The store lock
// is taken one database at a time, so a Palace read waits for one file.
func (s *IndexService) reconcileOwnerLoss() {
	if s == nil || s.store == nil {
		return
	}
	for _, database := range s.catalogNames() {
		// Read the files outside the Store lock first; the reconcile below
		// then finds the engine published and holds the lock for
		// milliseconds, not for the load.
		s.store.preloadEngine(database)
		s.reconcileOwnerLossDatabase(database)
	}
}

func (s *IndexService) reconcileOwnerLossDatabase(database string) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	engine, err := s.store.readExistingEngineLocked(database)
	if err != nil {
		s.markUnresolvedDatabase(database)
		return
	}
	changed := false
	candidate := cloneSnapshot(engine)
	for id, run := range candidate.IndexRuns {
		if !stateIsLive(run.State) {
			continue
		}
		markIndexOwnerLost(&run)
		run.Revision++
		run.CurrentMemoryID = 0
		candidate.IndexRuns[id] = run
		changed = true
	}
	if !changed {
		s.clearUnresolvedDatabase(database)
		return
	}
	s.store.engines[database] = candidate
	if _, saveErr := s.store.saveStateLocked(database, frameKindIndexRun, engine, stateTouch{}); saveErr != nil {
		delete(s.store.engines, database)
		s.markUnresolvedDatabase(database)
		s.store.semanticDiagnostic("error", "palace index maintenance", "module", "palace", "receipt", true, "action", "index", "database", database, "outcome", "owner_loss_reconcile_failed", "cause", "snapshot_save_failed")
		return
	}
	s.clearUnresolvedDatabase(database)
	s.store.semanticDiagnostic("info", "palace index maintenance", "module", "palace", "receipt", true, "action", "index", "database", database, "outcome", "owner_loss_reconciled", "cause", "owner_unavailable")
}

// resumeInterrupted resumes only the latest run in each database. A newer run
// represents later operator intent and must not resurrect an older run.
// ControlIndex persists the new attempt before launching the captured-profile
// worker; it does not run a provider call on this startup goroutine.
func (s *IndexService) resumeInterrupted() {
	if s == nil || s.store == nil {
		return
	}
	s.store.mu.RLock()
	latest := make([]indexRun, 0, len(s.store.catalog))
	for database := range s.store.catalog {
		engine := s.store.engines[database]
		if engine == nil {
			continue
		}
		selected, basis, candidates, found := latestIndexRun(engine, database)
		if !found {
			continue
		}
		s.logLatestRunPick("info", "boot_resume", database, selected, basis, candidates)
		if selected.State == indexStateInterrupted {
			latest = append(latest, selected)
		}
	}
	s.store.mu.RUnlock()
	sort.Slice(latest, func(i, j int) bool { return latest[i].Database < latest[j].Database })
	for _, run := range latest {
		if s.ctx.Err() != nil {
			return
		}
		// A run can resume when its recorded profile names the model and the input
		// scheme. Dimensions 0 means "not yet known": a run interrupted before its
		// first successful embedding resumes and learns them from its next one
		// (index_worker.go). A digest is not required: none is observed any more
		// (jeff 2026-11-27 14:58).
		if run.Profile.Model == "" || run.Profile.InputScheme == "" {
			s.reportAutoResumeFailure(run, "captured_profile_unavailable")
			continue
		}
		_, err := s.ControlIndex(workerContext(s.ctx, WriterKindIndexWorker, run.RunID), seam.PalaceIndexControl{
			CommandID: "index-auto-resume-" + string(seam.NewOpaqueID()), Database: run.Database,
			RunID: run.RunID, Action: "resume"})
		if err != nil && s.ctx.Err() == nil {
			s.reportAutoResumeFailure(run, errorCause(err))
		}
	}
}

func (s *IndexService) reportAutoResumeFailure(run indexRun, cause string) {
	s.store.mu.Lock()
	engine, err := s.store.readExistingEngineLocked(run.Database)
	if err == nil {
		current, ok := engine.IndexRuns[run.RunID]
		if ok && current.State == indexStateInterrupted {
			candidate := cloneSnapshot(engine)
			current.LastError = "Automatic resume could not start. Use Resume unfinished to retry."
			current.UpdatedAt, current.Revision = indexNow(), current.Revision+1
			candidate.IndexRuns[run.RunID] = current
			s.store.engines[run.Database] = candidate
			_, err = s.store.saveStateLocked(run.Database, frameKindIndexRun, engine, stateTouch{})
			if err != nil {
				delete(s.store.engines, run.Database)
			}
		}
	}
	s.store.mu.Unlock()
	if err != nil {
		s.markRuntimeFailure(run.Database, run.RunID, "Automatic index resume could not save its failure state.")
	} else {
		s.changed(run.Database)
	}
	s.indexDiagnostic("error", run.RunID, run.Database, "automatic_resume_failed", cause)
}
