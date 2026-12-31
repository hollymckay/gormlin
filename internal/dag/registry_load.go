package dag

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) loadRegistry(notices *[]func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked(notices)
}

// loadLocked enters and returns with mu held. The scan and boot repairs run
// outside mu. Exact writes and lifecycle changes published meanwhile win over
// the bulk snapshot, even if the scan read those files before the changes.
func (s *Store) loadLocked(notices *[]func()) error {
	for s.reg.loading != nil {
		done := s.reg.loading
		s.mu.Unlock()
		<-done
		s.mu.Lock()
	}
	if s.reg.loaded {
		return nil
	}
	done := make(chan struct{})
	s.reg.loading = done
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.reg.loading = nil
		close(done)
	}()
	staged, err := s.loadRuns(notices)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.publishLoadedRunsLocked(staged)
	s.mu.Unlock()
	return nil
}

func (s *Store) publishLoadedRunsLocked(staged map[seam.OpaqueID]*runRow) {
	for id := range s.reg.dropped {
		delete(staged, id)
	}
	for id, run := range s.reg.runs {
		staged[id] = run
	}
	s.reg.runs, s.reg.loaded, s.reg.dropped = staged, true, nil
}

func (s *Store) putRunLocked(id seam.OpaqueID, run *runDoc) {
	if s.reg.runs == nil {
		s.reg.runs = make(map[seam.OpaqueID]*runRow)
	}
	if needsRegistry(run) {
		delete(s.reg.finished, id)
		delete(s.reg.dropped, id)
		s.reg.runs[id] = liveRunHeader(run)
	} else {
		s.reg.retainCompletion(run)
		delete(s.reg.runs, id)
		if !s.reg.loaded {
			if s.reg.dropped == nil {
				s.reg.dropped = make(map[seam.OpaqueID]bool)
			}
			s.reg.dropped[id] = true // supersede a cold scan's older candidate
		}
	}
	s.reg.catalog++
}

func (s *Store) loadRuns(notices *[]func()) (staged map[seam.OpaqueID]*runRow, err error) {
	started := time.Now()
	var files, runs int
	var listDuration time.Duration
	defer func() {
		if err == nil && staged == nil {
			return
		}
		elapsed := time.Since(started)
		*notices = append(*notices, func() {
			fields := []any{"module", "dag", "receipt", true, "files", files, "runs", runs,
				"source", "recovery_envelopes", "rows", runs, "list_ms", listDuration.Milliseconds(), "elapsed_ms", elapsed.Milliseconds()}
			if err != nil {
				s.log.Warn("dag runs load failed", append(fields, "error", err)...)
				return
			}
			s.log.Info("dag runs loaded", fields...)
		})
	}()
	jobs, err := s.jobs()
	if err != nil {
		return nil, err
	}
	list, err := jobs.ListRecoveryEnvelopes(kindDAG)
	listDuration = time.Since(started)
	if err != nil {
		return nil, err
	}
	files = len(list)
	staged = make(map[seam.OpaqueID]*runRow, files)
	for _, envelope := range list {
		if settledInterruption(envelope) {
			continue
		}
		job, err := jobs.ReadActiveExact(envelope.ID)
		if jobfiles.IsMissing(err) {
			continue // archived or removed since discovery
		}
		if err != nil {
			return nil, err
		}
		if job.Kind != kindDAG {
			continue
		}
		run, ok := s.stageLoadedRun(job, notices)
		if !ok {
			continue
		}
		// Migrated IDs carry their obligation in the listing only. The
		// evidence owner confirms any prior export at this exact revision.
		if needsRegistry(run) {
			staged[run.RunID] = runHeader(run)
		}
	}
	runs = len(staged)
	return staged, nil
}

// stageLoadedRun decodes one run file and, when the file disagrees with the run it holds (a stop that was
// requested but never settled, a cut-off run saved as held, or an envelope state or cause that does not match), repairs it. ok is false for a
// file that cannot be decoded; it is logged and the run is skipped.
func (s *Store) stageLoadedRun(job jobfiles.Job, notices *[]func()) (*runDoc, bool) {
	run, err := decodeRun(job)
	if err != nil {
		*notices = append(*notices, func() {
			s.log.Error("dag run file unreadable", "module", "dag", "job_id", job.ID, "error", err.Error(), "effect", "run skipped at load")
		})
		return nil, false
	}
	if run.State == "held" && cutOffUnfinished(run) {
		run.State = "interrupted" // an older build saved a run cut off by a restart as held
		run.touch()
	}
	state := envelopeState(run)
	if (run.StopRequested && !terminalGoalDAGRun(run.State)) || job.State != state || job.Cause != runCause(run, state) {
		run = s.repairLoadedRun(job, run, notices)
	}
	return run, true
}

func (s *Store) repairLoadedRun(job jobfiles.Job, run *runDoc, notices *[]func()) *runDoc {
	finish, err := s.beginExactRunWrite(run.RunID)
	if err != nil {
		*notices = append(*notices, func() {
			s.log.Warn("DAG bulk repair could not acquire run placement", "module", "dag", "run_id", run.RunID, "cause", diagnosticCause(err))
		})
		return run
	}
	defer finish()
	rl := s.runLock(run.RunID)
	rl.Lock()
	defer rl.Unlock()
	s.mu.Lock()
	changed := s.reg.runs[run.RunID] != nil || s.reg.dropped[run.RunID]
	s.mu.Unlock()
	if changed {
		return run // the publication overlay will replace or remove this candidate
	}
	repaired, saved := s.settleStoppedAtLoad(run, job, notices)
	if !saved {
		s.matchEnvelope(run, job, notices)
	}
	return repaired
}
