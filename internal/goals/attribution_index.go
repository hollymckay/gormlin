package goals

import (
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The attempt/origin -> goal index and the staged-membership state (see attribution_batch.go for the design).

type attemptOwner struct {
	goal     seam.OpaqueID
	revision uint64
	role     string
}

type revisionKey struct {
	goal     seam.OpaqueID
	revision uint64
}

type attribution struct {
	buildMu             sync.Mutex // serializes the one-time index build (file reads); never held with mu
	childRecoveryMu     sync.Mutex
	mu                  sync.Mutex // guards everything below; held only for map operations
	built               bool
	dirty               bool // reconcile archive/restore against body-free envelopes
	rows                map[seam.OpaqueID]goalRow
	loading             map[seam.OpaqueID]*indexRead
	operations, items   map[seam.OpaqueID][]*seam.GoalControlEvent
	attempt             map[seam.OpaqueID]attemptOwner
	origin              map[seam.OpaqueID]seam.OpaqueID
	conv                map[seam.OpaqueID][]childConversationOwner
	legacyChildren      map[seam.OpaqueID]seam.OpaqueID
	legacyChildFailures map[seam.OpaqueID]map[seam.OpaqueID]error // conversation -> exact origins
	valid               map[revisionKey]struct{}                  // goal revisions already confirmed to exist
	pending             map[seam.OpaqueID][]membershipRecord
	timers              map[seam.OpaqueID]*time.Timer
}

func (s *Store) attemptOwnerOf(attempt seam.OpaqueID) (attemptOwner, bool) {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	o, ok := s.attr.attempt[attempt]
	return o, ok
}

func (s *Store) forgetAttempt(attempt seam.OpaqueID) {
	s.attr.mu.Lock()
	delete(s.attr.attempt, attempt)
	s.attr.mu.Unlock()
}

func (s *Store) originOwnerOf(origin seam.OpaqueID) (seam.OpaqueID, bool) {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	id, ok := s.attr.origin[origin]
	return id, ok
}

func (s *Store) noteOrigin(origin, goalID seam.OpaqueID) {
	s.attr.mu.Lock()
	if s.attr.origin != nil {
		s.attr.origin[origin] = goalID
	}
	s.attr.mu.Unlock()
}

func (s *Store) forgetOrigin(origin seam.OpaqueID) {
	s.attr.mu.Lock()
	delete(s.attr.origin, origin)
	s.attr.mu.Unlock()
}

func (s *Store) revisionConfirmed(goalID seam.OpaqueID, revision uint64) bool {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	_, ok := s.attr.valid[revisionKey{goalID, revision}]
	return ok
}

func (s *Store) confirmRevision(goalID seam.OpaqueID, revision uint64) {
	s.attr.mu.Lock()
	if s.attr.valid != nil {
		s.attr.valid[revisionKey{goalID, revision}] = struct{}{}
	}
	s.attr.mu.Unlock()
}
