package goals

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

// moveLegacyInBackground moves a goal file that still holds its history inline to the sidecar, off the caller's
// path. A goal is normally split the first time it is saved, and an unfinished one at boot
// (MarkInterruptedAtBoot); a goal that is only ever read would keep paying to scan its multi-megabyte file on every
// load, so the first read that sees one asks for the move here. The move is an ordinary save under the goal's own
// lock, so no reader waits for it and a writer of the same goal simply goes first or after.
func (s *Store) moveLegacyInBackground(id seam.OpaqueID) {
	s.mem.Lock()
	if s.moving == nil {
		s.moving = map[seam.OpaqueID]bool{}
	}
	if s.moving[id] {
		s.mem.Unlock()
		return
	}
	s.moving[id] = true
	s.mem.Unlock()
	go func() {
		defer func() {
			s.mem.Lock()
			delete(s.moving, id)
			s.mem.Unlock()
		}()
		unlock := s.lockGoal(id, "move_history_to_sidecar")
		defer unlock()
		g, err := s.loadForUpdate(id)
		if err == nil && g.body.State != seam.GoalPaused && g.hist != nil && g.hist.isLegacy() {
			g.trigger = "history_move"
			err = s.save(g)
		}
		if err != nil && !isMissingGoal(err) {
			s.log.Warn("goal history could not be moved to its sidecar", "module", "goals", "goal_id", id, "cause", err.Error(),
				"effect", "the goal keeps working from its file; the move is tried again the next time it is read")
		}
	}()
}

func (e *cachedHistory) isLegacy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.legacy
}
