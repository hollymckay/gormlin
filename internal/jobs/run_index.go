package jobs

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// runIndex is which command jobs each DAG run started, by job id. A job's run is its Producer.Upstream.RunID, set
// when the job is admitted and never rewritten, so the index only grows: every write of a command job file adds
// its job (writeBody), and so does every archived job read (readArchived). It is filled once per process from the
// jobs already on disk (buildRunIndex), the first time a run's jobs are asked for.
//
// Before it existed, JobsForRun decoded every hot command job and walked every archived one for each run it was
// asked about, then kept the few with that run id: at the 2026-11-24 boot on a copy of Jeff's data that was 41.7 s
// of CPU for 112 runs (gormlin_bugs:270). Now a run's jobs are its ids here, each read by id.
type runIndex struct {
	mu    sync.Mutex
	build sync.Mutex // one fill at a time; the next caller finds it built
	built bool
	byRun map[seam.OpaqueID]map[seam.OpaqueID]struct{}
}

func (x *runIndex) add(record seam.JobRecord) {
	up := record.Producer.Upstream
	if up == nil || up.RunID == "" || record.JobID == "" {
		return
	}
	x.addKey(up.RunID, record.JobID)
}
func (x *runIndex) addKey(run, id seam.OpaqueID) {
	if run == "" {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.byRun == nil {
		x.byRun = map[seam.OpaqueID]map[seam.OpaqueID]struct{}{}
	}
	set := x.byRun[run]
	if set == nil {
		set = map[seam.OpaqueID]struct{}{}
		x.byRun[run] = set
	}
	set[id] = struct{}{}
}

func (x *runIndex) ids(run seam.OpaqueID) []seam.OpaqueID {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]seam.OpaqueID, 0, len(x.byRun[run]))
	for id := range x.byRun[run] {
		out = append(out, id)
	}
	return out
}

func (x *runIndex) drop(run, id seam.OpaqueID) {
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.byRun[run], id)
}

func (x *runIndex) isBuilt() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.built
}

// buildRunIndex fills the index from the command jobs on disk: the hot ones decoded once, and the archived ones
// read once per process (archivedRecords keeps them). A failed fill leaves the index unbuilt, so the next caller
// tries again; nothing it added is wrong, since an entry is only ever a job's own run id.
func (s *Store) buildRunIndex(ctx context.Context) error {
	if s.runs.isBuilt() {
		return nil
	}
	s.runs.build.Lock()
	defer s.runs.build.Unlock()
	if s.runs.isBuilt() {
		return nil
	}
	began := time.Now()
	s.mu.Lock()
	hot, err := s.commandRows()
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("command jobs by run could not be indexed", "module", "jobs", "stage", "hot", "cause", err.Error(), "elapsed_ms", time.Since(began).Milliseconds(),
			"effect", "a run's command jobs are not listed now; the next request tries again")
		return err
	}
	archived, read, err := s.archivedRecords(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.log.Warn("command jobs by run could not be indexed", "module", "jobs", "stage", "archive", "cause", err.Error(), "elapsed_ms", time.Since(began).Milliseconds(),
				"effect", "a run's command jobs are not listed now; the next request tries again")
		}
		return err
	}
	for _, b := range hot {
		s.runs.addKey(b.run, b.key.id)
	}
	for _, record := range archived {
		s.runs.addKey(record.run, record.key.id)
	}
	s.runs.mu.Lock()
	s.runs.built = true
	runs := len(s.runs.byRun)
	s.runs.mu.Unlock()
	s.log.Info("command jobs by run indexed", "module", "jobs", "receipt", true, "hot_jobs", len(hot), "archived_jobs", len(archived), "archived_read_now", read,
		"runs", runs, "elapsed_ms", time.Since(began).Milliseconds(), "effect", "a run's command jobs are read by id from now on")
	return nil
}

// JobsForRun returns the jobs started by a DAG run, oldest first, including those the storage sweep archived: the
// run's evidence and history list them. Each is read by id (hot or archived); one that is gone since it was indexed
// is left out and forgotten.
func (s *Store) JobsForRun(ctx context.Context, run seam.OpaqueID) ([]seam.JobRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, runJobsIncomplete{cause: err, notReached: -1}
	}
	if err := s.buildRunIndex(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, runJobsIncomplete{cause: err, notReached: -1}
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, runJobsIncomplete{cause: err, notReached: -1}
	}
	ids := s.runs.ids(run)
	jobs := make([]seam.JobRecord, 0, len(ids))
	s.mu.Lock()
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, runJobsIncomplete{cause: err, notReached: -1}
		}
		b, err := s.loadRetained(seam.JobTarget{JobID: id})
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				s.mu.Unlock()
				return nil, runJobsIncomplete{cause: err, notReached: -1}
			}
			var typed *Error
			if errors.As(err, &typed) && typed.Code == seam.CodeJobMissing {
				s.runs.drop(run, id)
				s.log.Debug("run command job no longer retained", "module", "jobs", "run_id", run, "job_id", id, "effect", "left out of the run's jobs")
				continue
			}
			s.mu.Unlock()
			return nil, err
		}
		jobs = append(jobs, b.Record)
	}
	s.mu.Unlock()
	sort.SliceStable(jobs, func(i, j int) bool {
		if !jobs[i].CreatedAt.Equal(jobs[j].CreatedAt) {
			return jobs[i].CreatedAt.Before(jobs[j].CreatedAt)
		}
		return jobs[i].JobID < jobs[j].JobID
	})
	return jobs, nil
}

type runJobsIncomplete struct {
	cause      error
	notReached int
}

func (e runJobsIncomplete) Error() string       { return e.cause.Error() }
func (e runJobsIncomplete) Unwrap() error       { return e.cause }
func (e runJobsIncomplete) JobsNotReached() int { return e.notReached }
