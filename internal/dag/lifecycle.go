package dag

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// KindDAG is the jobs-home kind this package owns, for the lifecycle owner table.
const KindDAG = kindDAG

// JobDropped forgets a run that was archived or deleted, so no list or lookup
// serves it any more.
func (s *Store) JobDropped(id string, deleted bool) error {
	notify, err := s.JobDroppedDeferred(id, deleted)
	if notify != nil {
		notify()
	}
	return err
}

// JobDroppedDeferred updates the projection now and returns its diagnostic
// for the lifecycle owner to publish after all placement locks are released.
func (s *Store) JobDroppedDeferred(id string, _ bool) (func(), error) {
	rl := s.runLock(seam.OpaqueID(id)) // a write in flight for this run finishes first
	rl.Lock()
	defer rl.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reg.loaded {
		if s.reg.dropped == nil {
			s.reg.dropped = make(map[seam.OpaqueID]bool)
		}
		s.reg.dropped[seam.OpaqueID(id)] = true
	}
	delete(s.reg.runs, seam.OpaqueID(id))
	delete(s.reg.finished, seam.OpaqueID(id))
	s.reg.catalog++
	return func() { s.log.Info("dag run dropped from registry", "module", "dag", "run_id", id) }, nil
}

// JobRestored puts an unarchived run in the projection, including during a bulk load.
func (s *Store) JobRestored(job jobfiles.Job) error {
	notify, err := s.JobRestoredDeferred(job)
	if notify != nil {
		notify()
	}
	return err
}

// JobRestoredDeferred leaves its diagnostic to the outer lifecycle owner.
func (s *Store) JobRestoredDeferred(job jobfiles.Job) (func(), error) {
	rl := s.runLock(seam.OpaqueID(job.ID))
	rl.Lock()
	defer rl.Unlock()
	r, err := decodeRun(job)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.putRunLocked(r.RunID, r)
	s.mu.Unlock()
	return func() {
		s.log.Info("dag run restored to registry", "module", "dag", "run_id", r.RunID, "state", r.State)
	}, nil
}
