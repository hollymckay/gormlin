package goals

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RecordGoalUsageAttributionRepairs records repairs for one goal and writes
// the goal file at most once. Recovery attributes every usage attempt of a child
// operation; a long child has hundreds, and saving after each one rewrote the
// whole goal file (and told every reader it changed) once per attempt - 927
// times in three minutes at the 2026-11-22 04:26 restart. A repair that fails
// is reported and skipped; the others are still recorded, as when each was
// saved alone. It reports, per repair, whether it changed the goal's accounting.
func (s *Store) RecordGoalUsageAttributionRepairs(ctx context.Context, repairs []seam.GoalUsageAttributionRepair) ([]bool, error) {
	changes := make([]bool, len(repairs))
	if len(repairs) == 0 {
		return changes, nil
	}
	first := repairs[0]
	if err := validateAttributionRepair(&first); err != nil {
		return changes, err
	}
	goalID := first.Candidate.GoalID
	if err := s.indexWorking(ctx); err != nil {
		return changes, err
	}
	var unknown []seam.OpaqueID
	for _, repair := range repairs {
		if _, held := s.attemptOwnerOf(repair.AttemptID); !held && repair.AttemptID != "" {
			unknown = append(unknown, repair.AttemptID)
		}
	}
	if err := s.indexLinks(ctx, "attempt", unknown...); err != nil {
		return changes, err
	}
	asked := time.Now()
	// A repair decides which goal an attempt belongs to across every goal (link lock), then writes this one.
	s.cross.link.Lock()
	defer s.cross.link.Unlock()
	unlock, goalWait := s.lockGoalTimed(goalID, "attribution_repairs")
	defer unlock()
	locked := time.Now()
	var failures []error
	var observed []seam.GoalUsageAttributionRepair
	applied, saved := 0, false
	// One line per pass, where its outcome is known: what the pass changed, how long it waited for the locks and
	// how long it held them. Quiet passes (nothing changed, no failure, under 50 ms) are counted by the recovery
	// run's own summary instead of logged one by one.
	defer func() {
		changed := 0
		for _, c := range changes {
			if c {
				changed++
			}
		}
		hold := time.Since(locked)
		if changed == 0 && len(failures) == 0 && hold < 50*time.Millisecond {
			return
		}
		attrs := []any{"goal_id", goalID, "work_origin_id", first.Candidate.WorkOriginID, "disposition", first.Disposition, "rows", len(repairs),
			"applied", applied, "changed", changed, "failed", len(failures), "goal_saved", saved, "wait_ms", locked.Sub(asked).Milliseconds(),
			"goal_lock_wait_ms", goalWait.Milliseconds(), "elapsed_ms", hold.Milliseconds()}
		if len(failures) > 0 {
			attrs = append(attrs, "cause", errors.Join(failures...).Error())
		}
		s.logEvent("goal usage attribution repair pass", attrs...)
	}()
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		failures = append(failures, err)
		return changes, err
	}
	if g.body.State == seam.GoalPaused {
		return changes, nil
	}
	for i, repair := range repairs {
		if i > 0 {
			if err = validateAttributionRepair(&repair); err == nil && repair.Candidate.GoalID != goalID {
				err = fmt.Errorf("goals: attribution repair batch names goal %s, not %s", repair.Candidate.GoalID, goalID)
			}
			if err != nil {
				failures = append(failures, err)
				continue
			}
		} else {
			repair = first
		}
		done, changed, fresh, applyErr := s.applyAttributionRepair(g, repair)
		if applyErr != nil {
			failures = append(failures, applyErr)
			continue
		}
		applied++
		changes[i] = changed
		if fresh {
			observed = append(observed, done)
		}
	}
	if applied == 0 {
		return changes, errors.Join(failures...)
	}
	if len(observed) > 0 || g.hasPendingRepairWrites() {
		if err = s.save(g); err != nil {
			for i := range changes {
				changes[i] = false
			}
			failures = append(failures, err)
			return changes, errors.Join(failures...)
		}
		saved = true
	}
	for _, done := range observed {
		c := done.Candidate
		s.logEvent("goal child usage attribution recovery observed", "goal_id", c.GoalID, "goal_revision", c.GoalRevision,
			"work_origin_id", c.WorkOriginID, "parent_operation_id", c.ParentOperationID, "operation_id", done.Source.OperationID,
			"attempt_id", done.AttemptID, "disposition", done.Disposition, "cause_type", done.Cause, "batch_size", len(repairs))
	}
	return changes, errors.Join(failures...)
}

// Repairs only append memberships, unallocated attempts and observations.
// Compare with committed history, not the loaded goal: load overlays pending
// memberships, and an observation can be new without changing accounting.
func (g *goal) hasPendingRepairWrites() bool {
	e := g.hist
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.legacy || len(g.body.Memberships) != len(e.h.Memberships) ||
		len(g.body.Unallocated) != len(e.h.Unallocated) || len(g.body.Repairs) != len(e.h.Repairs)
}
