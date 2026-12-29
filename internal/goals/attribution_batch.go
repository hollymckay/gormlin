package goals

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Usage attribution is the cheap, frequent write: every provider attempt of a goal-bound operation adds one
// membership row to the goal. Rewriting the whole goal file (~1 MB on a long goal, 300-590 ms) for each
// attempt, every 5-15 s, was the cost. Instead the row is staged in memory and written with the goal's next
// save, or by the flush timer at most every attributionFlushEvery, or at shutdown (FlushAttribution).
//
// Why batching in memory and not a sidecar log: a membership stays inside the goal body, so history paging,
// budgets, accounting recovery, retention and delete-guards keep reading one file. Every Store read of a goal
// (load, all) lays the staged rows over what the file holds (overlay), so budgets and usage views see an attempt
// the moment it is attributed, flushed or not. The process trusts its own memory, as the file does after a flush.
//
// A hard kill loses at most the last attributionFlushEvery of rows. Nothing budget-critical depends on them:
// budget checks read through the overlay in this process, a boundary decision saves the goal and so writes the
// staged rows with it, and attempts are still recorded by the usage store, from which accounting recovery
// (accounting_recovery.go, attribution_recovery_*.go) reattributes on the next boot.
//
// The same index answers "which goal owns this attempt / child origin" without decoding every goal. It is
// built once, lazily, from the goals the store holds; after that it follows the writes made here. Lock order:
// attr.mu is a leaf (attr.mu is never held across file I/O).

// attributionFlushEvery is the longest a staged membership waits before it is written.
var attributionFlushEvery = 30 * time.Second

// First-invocation recovery cannot reconstruct a later child wake. Flush this
// goal before handoff, using only its own lock during the disk write.
func (s *Store) AttributeWokenChildUsage(ctx context.Context, snapshot seam.GoalExecutionSnapshot, attempt seam.OpaqueID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.AttributeUsageAttempt(ctx, snapshot.GoalID, snapshot.GoalRevision, attempt, snapshot.WorkRole); err != nil {
		return err
	}
	return s.flushGoalAttribution(snapshot.GoalID, "woken_child_before_dispatch")
}

// stageMembership records the attempt as attributed to the goal now, in memory, and arms the flush timer. The
// row reaches the file with the goal's next save or the timer, whichever is first.
func (s *Store) stageMembership(goalID seam.OpaqueID, rec membershipRecord) {
	s.attr.mu.Lock()
	if s.attr.attempt != nil {
		s.attr.attempt[rec.AttemptID] = attemptOwner{goal: goalID, revision: rec.GoalRevision, role: rec.WorkRole}
	}
	if s.attr.pending == nil {
		s.attr.pending = map[seam.OpaqueID][]membershipRecord{}
	}
	s.attr.pending[goalID] = append(s.attr.pending[goalID], rec)
	s.armFlushLocked(goalID)
	s.attr.mu.Unlock()
}

// armFlushLocked starts the goal's flush timer unless one is running. The caller holds attr.mu.
func (s *Store) armFlushLocked(goalID seam.OpaqueID) {
	if s.attr.timers == nil {
		s.attr.timers = map[seam.OpaqueID]*time.Timer{}
	}
	if s.attr.timers[goalID] != nil {
		return
	}
	s.attr.timers[goalID] = time.AfterFunc(attributionFlushEvery, func() { s.flushGoalAttribution(goalID, "interval") })
}

// overlay lays the goal's staged memberships over the body just read, so every reader sees them. A row already
// in the body (written by a save that has not yet settled) is not added twice.
func (s *Store) overlay(g *goal) {
	s.attr.mu.Lock()
	staged := s.attr.pending[g.id()]
	if len(staged) == 0 {
		s.attr.mu.Unlock()
		return
	}
	staged = append([]membershipRecord(nil), staged...)
	s.attr.mu.Unlock()
	have := make(map[seam.OpaqueID]struct{}, len(g.body.Memberships))
	for _, m := range g.body.Memberships {
		have[m.AttemptID] = struct{}{}
	}
	for _, m := range staged {
		if _, ok := have[m.AttemptID]; !ok {
			g.body.Memberships = append(g.body.Memberships, m)
		}
	}
}

// settleStaged drops the goal's staged rows that the saved body now holds and reports how many it dropped. When
// rows remain (staged during the save) the timer is kept or re-armed; when none do it is stopped.
func (s *Store) settleStaged(goalID seam.OpaqueID, saved []membershipRecord) int {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	staged := s.attr.pending[goalID]
	if len(staged) == 0 {
		return 0
	}
	have := make(map[seam.OpaqueID]struct{}, len(saved))
	for _, m := range saved {
		have[m.AttemptID] = struct{}{}
	}
	rest := staged[:0:0]
	for _, m := range staged {
		if _, ok := have[m.AttemptID]; !ok {
			rest = append(rest, m)
		}
	}
	done := len(staged) - len(rest)
	if len(rest) == 0 {
		delete(s.attr.pending, goalID)
		if t := s.attr.timers[goalID]; t != nil {
			t.Stop()
			delete(s.attr.timers, goalID)
		}
	} else {
		s.attr.pending[goalID] = rest
		s.armFlushLocked(goalID)
	}
	return done
}

func (s *Store) dropStaged(goalID seam.OpaqueID) int {
	s.attr.mu.Lock()
	defer s.attr.mu.Unlock()
	n := len(s.attr.pending[goalID])
	delete(s.attr.pending, goalID)
	if t := s.attr.timers[goalID]; t != nil {
		t.Stop()
		delete(s.attr.timers, goalID)
	}
	return n
}

// flushGoalAttribution writes one goal's staged memberships now. trigger says why ("interval", "shutdown").
// The line "goal usage attribution flushed" is logged by save, which is where the rows reach the file.
func (s *Store) flushGoalAttribution(goalID seam.OpaqueID, trigger string) error {
	s.attr.mu.Lock()
	// The timer that called this has fired; forget it so a failure below can arm another.
	if t := s.attr.timers[goalID]; t != nil {
		t.Stop()
		delete(s.attr.timers, goalID)
	}
	n := len(s.attr.pending[goalID])
	s.attr.mu.Unlock()
	if n == 0 {
		return nil
	}
	unlock := s.lockGoal(goalID, "flush_usage_attribution")
	defer unlock()
	g, err := s.loadForUpdate(goalID)
	if err == nil {
		g.trigger = trigger
		err = s.save(g)
	}
	if err == nil {
		return nil
	}
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code == seam.CodeJobMissing {
		s.log.Warn("goal usage attribution dropped", "module", "goals", "goal_id", goalID, "attempts", s.dropStaged(goalID), "trigger", trigger,
			"cause", err.Error(), "effect", "the goal no longer exists, so its staged usage rows have nowhere to go")
		return err
	}
	s.attr.mu.Lock()
	s.armFlushLocked(goalID)
	s.attr.mu.Unlock()
	s.log.Warn("goal usage attribution flush failed", "module", "goals", "goal_id", goalID, "attempts", n, "trigger", trigger,
		"cause_type", fmt.Sprintf("%T", err), "cause", err.Error(), "effect", "the rows stay in memory and every reader still sees them; the flush is retried")
	return err
}

// FlushAttribution writes every goal's staged usage memberships. The host calls it at shutdown.
func (s *Store) FlushAttribution(trigger string) error {
	if s == nil {
		return nil
	}
	s.attr.mu.Lock()
	ids := make([]seam.OpaqueID, 0, len(s.attr.pending))
	for id := range s.attr.pending {
		ids = append(ids, id)
	}
	s.attr.mu.Unlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var out error
	for _, id := range ids {
		out = errors.Join(out, s.flushGoalAttribution(id, trigger))
	}
	return out
}

// isMissingGoal reports whether err says the goal's file does not exist.
func isMissingGoal(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && typed.Code == seam.CodeJobMissing
}
