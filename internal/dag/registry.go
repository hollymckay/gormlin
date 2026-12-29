package dag

import (
	"encoding/json"
	"errors"
	"sort"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// errNoChange, returned from a mutate callback, means nothing needed to
// change: the run is neither rewritten nor is an error reported.
var errNoChange = errors.New("dag: no change")

// kindDAG is the jobs-home kind of every run file this package owns.
const kindDAG = "dag"

// The Store mutex guards the run list and routing fields.
type registry struct {
	loaded  bool
	loading chan struct{}
	dropped map[seam.OpaqueID]bool // lifecycle removals while the registry is cold
	runs    map[seam.OpaqueID]*runRow
	catalog int64 // in-process change counter for snapshots; resets at exit
	lastSeq int64 // last run sequence handed out by insert, so two inserts at once get distinct ones
	holdSeq int64 // last worker-hold sequence handed out, so two runs opening holds at once get distinct ones
}

func (s *Store) jobs() (*jobfiles.Store, error) {
	if s.homes == nil || s.homes.Jobs == nil {
		return nil, invalid("jobs_home_missing", "The jobs home is not open.")
	}
	return s.homes.Jobs, nil
}

func envelopeState(r *runDoc) string {
	switch r.State {
	case "completed":
		return jobfiles.StateDone
	case "failed":
		return jobfiles.StateFailed
	case "cancelled":
		return jobfiles.StateCancelled
	case "interrupted":
		return jobfiles.StateInterrupted
	case "held":
		return jobfiles.StateHeld
	}
	return jobfiles.StateRunning
}

func (s *Store) persistDeferred(r *runDoc, notices *[]func()) error {
	_, err := s.persistDeferredAttempt(r, notices)
	return err
}

// persistDeferredAttempt writes the run file with no prior state to compare
// (load-time repairs, log-export index). See persistRunFile.
func (s *Store) persistDeferredAttempt(r *runDoc, notices *[]func()) (attempted bool, err error) {
	attempted, _, err = s.persistRunFile(r, nil, notices)
	return attempted, err
}
func cloneRun(r *runDoc) (*runDoc, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var c runDoc
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if err := copyNativeRetryHostActors(r, &c); err != nil {
		return nil, err
	}
	if err := copyPendingAdmissionHostFields(r, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// read gives fn the current run. fn must treat it as read-only.
func (s *Store) read(id seam.OpaqueID, fn func(*runDoc) error) error {
	return s.readWithNotices(id, fn, nil)
}

// readWithNotices lets an outer admission owner defer load diagnostics until
// its own lock is released. Its caller flushes on success, error and panic.
func (s *Store) readWithNotices(id seam.OpaqueID, fn func(*runDoc) error, deferred *[]func()) error {
	var notices []func()
	s.mu.Lock()
	defer func() {
		original := recover()
		s.mu.Unlock()
		defer func() {
			if original != nil {
				panic(original)
			}
		}()
		if deferred != nil {
			*deferred = append(*deferred, notices...)
		} else {
			flushRunNotices(&notices)
		}
	}()
	if err := s.loadLocked(&notices); err != nil {
		return err
	}
	r, ok := s.reg.runs[id]
	if !ok {
		return invalid("run_missing", "The DAG run does not exist.")
	}
	run, _, err := s.readIndexedRun(id, r)
	if err != nil {
		return err
	}
	return fn(run)
}

// readAll gives fn every run in ascending sequence order.
func (s *Store) readAll(fn func([]*runRow) error) error {
	var notices []func()
	s.mu.Lock()
	defer func() {
		original := recover()
		s.mu.Unlock()
		defer func() {
			if original != nil {
				panic(original)
			}
		}()
		flushRunNotices(&notices)
	}()
	if err := s.loadLocked(&notices); err != nil {
		return err
	}
	all := make([]*runRow, 0, len(s.reg.runs))
	for _, r := range s.reg.runs {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Sequence < all[j].Sequence })
	return fn(all)
}

func (s *Store) catalogRevision() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reg.catalog
}

// appendLog adds a bounded log line to the run copy. outcome belongs to this
// transition's qualified observation, never to a later task state.
func (r *runDoc) appendLog(event, task, attempt, reason string, outcome seam.Outcome) *logDoc {
	r.NextLog++
	r.Logs = append(r.Logs, logDoc{Sequence: r.NextLog, TaskID: task, AttemptID: attempt, Event: event, Reason: reason, CreatedAt: now(), Outcome: string(outcome)})
	if len(r.Logs) > maxLogs {
		r.Logs = append([]logDoc(nil), r.Logs[len(r.Logs)-maxLogs:]...)
	}
	return &r.Logs[len(r.Logs)-1]
}
