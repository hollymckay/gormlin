package jobfiles

import (
	"errors"
	"sync"
	"time"
)

var ErrStoreClosed = errors.New("jobs store is closed")
var ErrStoreBusy = errors.New("jobs store still has active operations or notifications")

// SameAuthority compares the in-process root owner, not path aliases or any
// cross-process identity. An unresolved operation must retain the authority
// before its original wrapper can be closed.
func (s *Store) SameAuthority(other *Store) bool {
	return s != nil && other != nil && s.rootAuthority != nil && s.rootAuthority == other.rootAuthority
}

// AuthorityID distinguishes this process-local owner generation from a later
// authority opened at the same path after all earlier references are released.
// It returns empty for a closed wrapper. This is an observation, not a lease;
// callers needing stability must retain the authority or start an operation.
func (s *Store) AuthorityID() string {
	if s == nil || s.rootAuthority == nil {
		return ""
	}
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closed {
		return ""
	}
	return s.rootAuthority.generation
}

// beginUse keeps this wrapper's authority reference alive across an operation.
// A Close racing active work returns ErrStoreBusy rather than invalidating it.
func (s *Store) beginUse() (func(), error) {
	if s == nil {
		return nil, ErrStoreClosed
	}
	s.lifeMu.Lock()
	if s.closed {
		s.lifeMu.Unlock()
		return nil, ErrStoreClosed
	}
	s.uses++
	s.lifeMu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { s.lifeMu.Lock(); s.uses--; s.lifeMu.Unlock() }) }, nil
}

// RetainAuthority pins the root for an exact unresolved operation. Acquire it
// before I/O and release only after the owner has resolved or handed off the
// obligation. The returned release may outlive this wrapper.
func (s *Store) RetainAuthority() (func(), error) {
	if s == nil {
		return nil, ErrStoreClosed
	}
	s.lifeMu.Lock()
	if s.closed || !retainRoot(s.rootAuthority) {
		s.lifeMu.Unlock()
		return nil, ErrStoreClosed
	}
	root := s.rootAuthority
	s.lifeMu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { releaseRoot(root) }) }, nil
}

// beginSummaryWork admits one background refresh this store starts for its own
// catalog. Close refuses new ones and then waits for the admitted ones, because
// the refresh is the store's work, not a caller's operation.
func (s *Store) beginSummaryWork() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closed || s.closing {
		return false
	}
	s.dagSummary.workers.Add(1)
	return true
}

// beginIndexWork admits a requested full index build.
// It is the same shape as beginSummaryWork: the build is the store's work, so
// Close refuses new ones and waits for the admitted one instead of reporting a
// caller's operation.
func (s *Store) beginIndexWork() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closed || s.closing {
		return false
	}
	s.indexWork.Add(1)
	return true
}

// Close detaches only this wrapper. It refuses while a caller's operation or
// deferred notification still uses it; unresolved authority holds remain
// registered. A background refresh the store started itself is waited for
// rather than reported as busy work with an owner.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.lifeMu.Lock()
	if s.closed {
		s.lifeMu.Unlock()
		return nil
	}
	// No refresh may start from here, so the wait below covers every one that
	// is already running and nothing that begins after it.
	s.closing = true
	s.lifeMu.Unlock()
	started := time.Now()
	s.dagSummary.workers.Wait()
	// elapsed_us tells whether this close actually joined a refresh: a refresh
	// still finishing its bookkeeping after it published its rows is measured
	// here.
	s.log.Debug("jobs close joined the dag summary refresh", "module", "jobs",
		"elapsed_us", time.Since(started).Microseconds())
	// Join an explicit background listing before the caller tears the root down.
	indexStarted := time.Now()
	s.indexWork.Wait()
	s.log.Debug("jobs close joined the background index build", "module", "jobs",
		"elapsed_us", time.Since(indexStarted).Microseconds())
	// Transferred releases are retried without waiting while this wrapper and
	// its profile still own the root. Active owner reservations remain busy.
	_ = s.TryDrainFinalizationReleases()
	s.lifeMu.Lock()
	if s.closed {
		s.lifeMu.Unlock()
		return nil
	}
	if s.uses != 0 {
		s.closing = false
		s.lifeMu.Unlock()
		return ErrStoreBusy
	}
	s.closed = true
	s.sink.ref.Store(nil)
	s.rootAuthority.detachSink(s.sink)
	s.cleanup.Stop()
	root := s.rootAuthority
	s.lifeMu.Unlock()
	releaseRoot(root)
	return nil
}
