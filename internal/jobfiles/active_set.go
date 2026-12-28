package jobfiles

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
)

// The active set is the envelope (no body) of every job that has not reached
// a final state: everything except done, failed and cancelled (plus, for
// tracked kinds, the finished ones: see trackedKind). It is the small
// part of the full index that startup needs (the interrupted-work settle marks
// jobs that were still unfinished when the last process ended), so it is kept
// on disk (active_set_file.go) and answered by ListActiveEnvelopes without
// reading the jobs folder. It is a rebuildable cache: whenever the file cannot
// be trusted the set is derived from the full index, which is today's cold
// build, and the reason is logged.
//
// Every change reaches the set through the same calls that maintain the full
// index (indexPutLocked, indexRemoveLocked, dropIndexLocked), and every
// mutation of an envelope on disk first leaves a pending marker (see
// asetBeforeMutationLocked), so a crash between an envelope write and the
// set's own write is noticed at the next start instead of trusted.

// isTerminalState reports whether state is final for a job: it will not be
// settled at the next start. A state this package does not know is treated as
// unfinished, the safe side.
func isTerminalState(state string) bool {
	return state == StateDone || state == StateFailed || state == StateCancelled
}

// trackedKind is a kind whose finished jobs also stay in the set (as
// envelopes), so startup can list them without reading the jobs folder
// (ListTrackedEnvelopes). Child assignments: at boot every child conversation
// has to be known, finished or not. DAG runs: the alerts source reads only a
// run's state, cause and time, which the envelope carries.
func trackedKind(kind string) bool { return kind == TrackedChildKind || kind == TrackedDAGKind }

const (
	// TrackedChildKind is the jobs kind of a child assignment (conversation's
	// childJobKind).
	TrackedChildKind = "child"
	// TrackedDAGKind is the jobs kind of a DAG run (dag's kindDAG).
	TrackedDAGKind = "dag"
)

// keptInSet reports whether the set holds this job's envelope.
func keptInSet(job Job) bool { return !isTerminalState(job.State) || trackedKind(job.Kind) }

// activeSetState lives on the root authority and is guarded by rootAuthority.mu.
type activeSetState struct {
	enabled   bool           // a caller asked for the set; until then nothing is written to disk
	on        bool           // jobs is trusted and maintained by every change
	touched   bool           // an envelope changed before the set was enabled, so the file is behind
	cause     string         // why the set is not on (logged when it is rebuilt)
	jobs      map[string]Job // id -> envelope, Body nil
	seq       uint64         // bumped by every mutation start and every change of jobs
	saved     uint64         // seq the file on disk reflects
	marker    bool           // the pending marker exists on disk
	writing   bool           // the persister goroutine is running
	flushNow  bool           // the persister skips its debounce
	noPersist bool           // tests: never write, to simulate a crash
	inUse     atomic.Bool    // enabled, readable without mu (Close flushes only a set that was opened)
}

// ListActiveEnvelopes returns every unfinished job of kind ("" for all kinds
// but the DAG replay kind, as List), oldest first, without bodies. It is
// answered from the active set. The first call loads the set from its file,
// or, when the file cannot be trusted, builds the full index (logged with the
// cause) and derives it. A job that needs its body is read whole with Read.
func (s *Store) ListActiveEnvelopes(kind string) ([]Job, error) { return s.listFromSet(kind, false) }

// listFromSet answers ListActiveEnvelopes (unfinished jobs) and
// ListTrackedEnvelopes (every job of a tracked kind, finished too).
func (s *Store) listFromSet(kind string, finished bool) ([]Job, error) {
	finish, err := s.beginUse()
	if err != nil {
		return nil, err
	}
	defer finish()
	s.mu.Lock()
	after, err := s.ensureActiveSetLocked()
	var jobs []Job
	if err == nil {
		jobs = s.setLocked(kind, finished)
	}
	s.mu.Unlock()
	if after != nil {
		after()
	}
	if err != nil {
		return nil, err
	}
	sortJobs(jobs)
	return jobs, nil
}

// setLocked collects the envelopes of kind from the set (the unfinished ones,
// or with finished true every one it holds), or from the full index when the
// set could not be turned on.
func (s *Store) setLocked(kind string, finished bool) []Job {
	a := &s.aset
	wanted := func(job Job) bool {
		if !finished && isTerminalState(job.State) {
			return false
		}
		return (kind == "" && job.Kind != DAGReplayKind) || job.Kind == kind
	}
	if a.on {
		jobs := make([]Job, 0, len(a.jobs))
		for _, job := range a.jobs {
			if wanted(job) {
				job.Body = nil
				jobs = append(jobs, job)
			}
		}
		return jobs
	}
	// The full index holds immutable snapshots: take the envelope only, never
	// the packed body, and hand out a copy the caller owns.
	jobs := make([]Job, 0, len(s.active))
	for _, snap := range s.active {
		job := snap.job
		if wanted(job) {
			job.Body = nil
			jobs = append(jobs, job)
		}
	}
	return jobs
}

// ensureActiveSetLocked returns with mu held and either the set on or the
// full index built (the set could not be written). It releases mu while the
// index is read. The returned func, if any, logs and must run after mu is
// released.
func (s *Store) ensureActiveSetLocked() (func(), error) {
	a := &s.aset
	var after func()
	for !a.on {
		if !a.enabled {
			a.enabled = true
			a.inUse.Store(true)
			started := time.Now()
			if a.touched {
				a.cause = "jobs changed before the active set was opened"
			} else {
				jobs, size, cause := s.loadActiveSetFile()
				if cause == "" {
					a.jobs, a.on, a.seq, a.saved, a.marker = jobs, true, 0, 0, false
					n := len(jobs)
					return func() {
						s.log.Info("jobs active set loaded", "module", "jobs", "jobs", n, "bytes", size,
							"elapsed_ms", time.Since(started).Milliseconds(), "source", "file", "cause", "file current")
					}, nil
				}
				a.cause = cause
			}
		}
		if s.allIndexed {
			if after = s.asetAdoptLocked(s.active, 0, time.Now()); !a.on {
				return after, nil // the full index answers; the set stays off
			}
			continue
		}
		if s.indexTrigger == "" {
			s.indexTrigger = "active_set_rebuild"
		}
		if err := s.awaitActiveLocked(); err != nil {
			return after, err
		}
	}
	return after, nil
}

// asetAdoptLocked makes the full index the truth for the set. With the set
// off, it turns it on from index (the file is behind, so the pending marker
// goes down first). With the set on, it checks the maintained set against the
// index and replaces it, loudly, on any difference. The returned func logs and
// runs after mu is released.
func (s *Store) asetAdoptLocked(index map[string]*JobSnapshot, bytes int64, started time.Time) func() {
	a := &s.aset
	if !a.enabled {
		return nil
	}
	derived := make(map[string]Job)
	for id, snap := range index {
		job := snap.job
		if keptInSet(job) {
			job.Body = nil
			derived[id] = job
		}
	}
	if a.on {
		missing, extra, changed := diffEnvelopes(a.jobs, derived)
		if missing+extra+changed == 0 {
			return nil
		}
		had := len(a.jobs)
		a.jobs = derived
		a.seq++
		s.asetKickLocked()
		return func() {
			s.log.Warn("jobs active set differed from the full index", "module", "jobs", "set_jobs", had, "index_jobs", len(derived),
				"missing", missing, "extra", extra, "changed", changed, "effect", "the set was replaced by the full index's unfinished jobs")
		}
	}
	cause := a.cause
	if cause == "" {
		cause = "set was not on"
	}
	if !a.marker {
		if err := s.writeActiveMarker(); err != nil {
			a.cause = "pending marker not written: " + err.Error()
			why := a.cause
			return func() {
				s.log.Warn("jobs active set not enabled", "module", "jobs", "cause", why, "effect", "listings of unfinished jobs use the full index")
			}
		}
		a.marker = true
	}
	a.jobs, a.on, a.cause = derived, true, ""
	a.seq++
	s.asetKickLocked()
	n := len(derived)
	return func() {
		s.log.Info("jobs active set loaded", "module", "jobs", "jobs", n, "bytes", bytes,
			"elapsed_ms", time.Since(started).Milliseconds(), "source", "rebuilt", "cause", cause)
	}
}

// asetBeforeMutationLocked runs before any envelope is changed, moved or
// removed on disk. With the set on it raises the pending marker (once per
// burst of changes), so a crash from here until the persister has written the
// set and lowered the marker is seen at the next start. Before the set is
// enabled it only records that the file has fallen behind.
func (s *Store) asetBeforeMutationLocked() {
	a := &s.aset
	if !a.enabled {
		a.touched = true
		return
	}
	if !a.on {
		return
	}
	a.seq++
	if !a.marker {
		if err := s.writeActiveMarker(); err != nil {
			s.asetDropLocked("pending marker not written: " + err.Error())
			// The file may now be behind with no marker to say so: remove it.
			removeErr := s.files.Remove(activeSetFile)
			s.logAsync(slog.LevelWarn, "jobs active set disabled", "module", "jobs", "cause", a.cause, "file_remove_error", fmt.Sprint(removeErr),
				"effect", "the set is rebuilt from the full index the next time it is needed")
			return
		}
		a.marker = true
	}
	s.asetKickLocked()
}

// asetPutLocked records a committed envelope write in the set.
func (s *Store) asetPutLocked(job Job) {
	a := &s.aset
	if !a.on {
		return
	}
	if !keptInSet(job) {
		s.asetRemoveLocked(job.ID)
		return
	}
	job.Body = nil
	a.jobs[job.ID] = job
	a.seq++
}

// asetRemoveLocked records that the envelope left the active folder or ended.
func (s *Store) asetRemoveLocked(id string) {
	a := &s.aset
	if !a.on {
		return
	}
	if _, ok := a.jobs[id]; ok {
		delete(a.jobs, id)
		a.seq++
	}
}

// asetDropLocked turns the set off because a write's outcome is unknown (or
// the marker cannot be written). The file keeps its pending marker, so it is
// not trusted at the next start; the next full index build turns it on again.
func (s *Store) asetDropLocked(cause string) {
	a := &s.aset
	if !a.on {
		return
	}
	a.on, a.jobs, a.cause = false, nil, cause
}

// logAsync logs from a goroutine: a caller holds mu, and a log handler may
// list jobs.
func (s *Store) logAsync(level slog.Level, msg string, args ...any) {
	go s.log.Log(context.Background(), level, msg, args...)
}
