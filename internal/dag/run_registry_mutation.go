package dag

import (
	"errors"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// flushControlNotices runs a control's notices once its write is done. Stop and
// cancel take no activation lock (see stopRun). A panic from the operation
// retains precedence over any observer panic.
func (s *Store) flushControlNotices(notices *[]func()) {
	prior := recover()
	defer func() {
		if prior != nil {
			panic(prior)
		}
	}()
	flushRunNotices(notices)
}

type runLocks struct {
	writer     sync.Mutex
	enrollment sync.Mutex
	stopping   map[seam.OpaqueID]int // empty attempt fences the whole run
}

func (s *Store) locksForRun(id seam.OpaqueID) *runLocks {
	l, _ := s.runLocks.LoadOrStore(id, &runLocks{})
	return l.(*runLocks)
}

// runLock is the run's own write lock. It is taken before the registry lock
// and never while holding it.
func (s *Store) runLock(id seam.OpaqueID) *sync.Mutex {
	return &s.locksForRun(id).writer
}

// mutate runs fn on a private copy of the run. Only if fn returns nil is the
// copy written to the run's file and swapped in; fn must not call the
// conversation store, which may call back into this Store.
func (s *Store) mutate(id seam.OpaqueID, fn func(*runDoc) error) (result error) {
	return s.mutateWithNotices(id, fn, nil)
}

// mutateWithNotices allows an outer owner to flush after releasing its own
// lock. The caller must flush the returned notices on success, error and panic.
//
// Writers of one run take turns on its run lock. The registry lock is held
// only to read the current copy and to swap the new one in: the clone, fn and
// the file write all happen outside it, so a slow write to one run never makes
// a read, a Stop of another run or a new run wait.
func (s *Store) mutateWithNotices(id seam.OpaqueID, fn func(*runDoc) error, deferred *[]func()) (result error) {
	return s.mutateRun(id, false, fn, deferred)
}

func (s *Store) mutateRun(id seam.OpaqueID, exact bool, fn func(*runDoc) error, deferred *[]func()) (result error) {
	return s.mutateRunWait(id, exact, nil, fn, deferred)
}

// mutateRunWait with a non-nil wait is an exact write of a Stop or Cancel
// fence: it waits out another job's file write rather than failing busy.
func (s *Store) mutateRunWait(id seam.OpaqueID, exact bool, wait *fenceWait, fn func(*runDoc) error, deferred *[]func()) (result error) {
	var notices []func()
	var attemptedHere bool
	defer func() {
		original := recover()
		if original == nil && result != nil {
			result = &runWriteDispositionError{RunID: id, AttemptedHere: attemptedHere, Cause: result}
		}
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
	// A bulk reader may repair this run. Never await it while holding runLock.
	if exact {
		finish, err := s.beginExactRunWrite(id)
		if err != nil {
			return err
		}
		defer finish()
	} else if err := s.loadRegistry(&notices); err != nil {
		return err
	}
	rl := s.runLock(id)
	rl.Lock()
	defer rl.Unlock()

	s.mu.Lock()
	row := s.reg.runs[id]
	s.mu.Unlock()
	if !exact && row == nil {
		return invalid("run_missing", "The DAG run does not exist.")
	}
	r, expected, err := s.readIndexedRun(id, row)
	if err != nil {
		return err
	}
	c, err := cloneRun(r)
	if err != nil {
		return err
	}
	if err := fn(c); err != nil {
		if errors.Is(err, errNoChange) {
			return nil
		}
		return err
	}
	for mid, marker := range c.ControlReplay {
		if _, existed := r.ControlReplay[mid]; !existed && marker != nil && marker.Result.Revision == 0 {
			marker.Result.Revision = s.catalogRevision() + 1
		}
	}
	tellParent := keepTrueNotices(r, c)
	var adopted *runDoc
	if exact {
		attemptedHere, err = s.persistExactRunWait(expected, c, &notices, true, wait)
	} else {
		attemptedHere, adopted, err = s.persistRunFile(c, r, &notices)
	}
	if err != nil {
		cause := err.Error()
		effect := "the saved run is unchanged"
		if attemptedHere {
			effect = "write outcome could not be read back"
		}
		notices = append(notices, func() {
			s.log.Error("dag run write failed", "module", "dag", "run_id", id, "error", cause, "effect", effect)
		})
		if adopted != nil {
			s.mu.Lock()
			s.reg.runs[id] = liveRunHeader(adopted)
			s.reg.catalog++
			s.mu.Unlock()
		}
		return err
	}
	if tellParent {
		notices = append(notices, func() { s.publishNotices(id) })
	}
	if !exact {
		s.mu.Lock()
		s.putRunLocked(id, c)
		s.mu.Unlock()
	}
	return nil
}
