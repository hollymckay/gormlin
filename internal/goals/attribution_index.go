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
	attempt             map[seam.OpaqueID]attemptOwner
	origin              map[seam.OpaqueID]seam.OpaqueID
	conv                map[seam.OpaqueID][]childConversationOwner
	legacyChildren      map[seam.OpaqueID]seam.OpaqueID
	legacyChildFailures map[seam.OpaqueID]map[seam.OpaqueID]error // conversation -> exact origins
	valid               map[revisionKey]struct{}                  // goal revisions already confirmed to exist
	pending             map[seam.OpaqueID][]membershipRecord
	timers              map[seam.OpaqueID]*time.Timer
}

// ensureAttributionIndex builds the attempt and origin indexes from the goals on first use.
func (s *Store) ensureAttributionIndex() error {
	s.attr.mu.Lock()
	built := s.attr.built
	s.attr.mu.Unlock()
	if built {
		return nil
	}
	s.attr.buildMu.Lock()
	defer s.attr.buildMu.Unlock()
	s.attr.mu.Lock()
	built = s.attr.built
	s.attr.mu.Unlock()
	if built {
		return nil
	}
	started := time.Now()
	goals, err := s.withLists("memberships", "children")
	if err != nil {
		return err
	}
	attempts := map[seam.OpaqueID]attemptOwner{}
	origins := map[seam.OpaqueID]seam.OpaqueID{}
	convs := map[seam.OpaqueID][]childConversationOwner{}
	legacy := map[seam.OpaqueID]seam.OpaqueID{}
	for _, g := range goals {
		for _, m := range g.body.Memberships {
			if _, dup := attempts[m.AttemptID]; !dup {
				attempts[m.AttemptID] = attemptOwner{goal: g.id(), revision: m.GoalRevision, role: m.WorkRole}
			}
		}
		for _, c := range g.body.Children {
			if _, dup := origins[c.WorkOriginID]; !dup {
				origins[c.WorkOriginID] = g.id()
			}
			if c.Kind == "" && len(c.ConversationIDs) == 0 {
				legacy[c.WorkOriginID] = g.id()
			}
			for _, conversation := range c.ConversationIDs {
				convs[conversation] = append(convs[conversation], childConversationOwner{g.id(), c.WorkOriginID})
			}
		}
	}
	s.attr.mu.Lock()
	s.attr.attempt, s.attr.origin, s.attr.conv, s.attr.built = attempts, origins, convs, true
	s.attr.legacyChildren = legacy
	if s.attr.valid == nil {
		s.attr.valid = map[revisionKey]struct{}{}
	}
	s.attr.mu.Unlock()
	s.logEvent("goal attribution index built", "goals", len(goals), "attempts", len(attempts), "origins", len(origins), "child_conversations", len(convs), "elapsed_ms", time.Since(started).Milliseconds())
	return nil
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
