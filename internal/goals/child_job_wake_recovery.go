package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ChildJobWakeCandidate is the durable wake disposition for one exact job.
// A missing JobWake on a legacy child is deliberately never synthesized.
type ChildJobWakeCandidate struct {
	GoalID       seam.OpaqueID
	PrincipalID  seam.OpaqueID
	Job          seam.JobTarget
	GoalRevision uint64
	State        string
	Phase        string
	Decision     *seam.GoalContinuationDecision
}

// PendingChildJobWakes lists the child-job wakes of the goals in the jobs home. It reads them from the goal
// cache (goal_cache.go): the hot goals as this store last wrote or read them, which includes a wake this store
// just committed. It never lists or opens the archive: an archived goal is finished and its wakes were never
// recovered (the scan this replaced listed all ~20k archived jobs on every call and then skipped every
// archived goal; gormlin_bugs:270). It takes no goal lock, so a jobfiles state callback can inspect its
// just-committed wake without reentering a writer. A goal that cannot be decoded is an error, never a goal
// with no wakes.
func (s *Store) PendingChildJobWakes(ctx context.Context) ([]ChildJobWakeCandidate, error) {
	started := time.Now()
	if _, err := s.jobs(); err != nil {
		return nil, fmt.Errorf("goal child wake recovery jobs authority unavailable: %v", err)
	}
	all, err := s.unfinished()
	if err != nil {
		return nil, fmt.Errorf("goal child wake recovery read goals: %w", err)
	}
	var out []ChildJobWakeCandidate
	defer func() {
		if s.log != nil {
			s.log.Debug("goal child wakes listed", "module", "goals", "source", "goal cache (jobs home; archive not read)",
				"goals", len(all), "candidates", len(out), "elapsed_ms", time.Since(started).Milliseconds())
		}
	}()
	for _, g := range all {
		if g.body.State == seam.GoalPaused {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, c := range g.body.Children {
			if c.Kind != childKindJob || c.JobWake == nil {
				continue
			}
			switch c.JobWake.State {
			case "pending", "started", "finished", "not_required":
			default:
				return nil, fmt.Errorf("goal %s child job %s has an unknown wake disposition %q", g.id(), c.WorkOriginID, c.JobWake.State)
			}
			if c.WorkOriginID == "" || c.JobAttemptID == "" || c.JobWake.GoalRevision == 0 || g.body.PrincipalID == "" {
				return nil, fmt.Errorf("goal %s has an incomplete child job wake identity", g.id())
			}
			if c.JobWake.State == "not_required" || goalEnded(g) {
				continue
			}
			candidate := ChildJobWakeCandidate{GoalID: g.id(), PrincipalID: g.body.PrincipalID,
				Job: seam.JobTarget{JobID: c.WorkOriginID, JobAttemptID: c.JobAttemptID}, GoalRevision: c.JobWake.GoalRevision, State: c.State, Phase: c.JobWake.State}
			for _, decision := range g.body.Decisions {
				if decision.BoundaryCommandID != c.WorkOriginID {
					continue
				}
				if candidate.Decision != nil {
					return nil, fmt.Errorf("goal %s has conflicting child wake decisions for job %s", g.id(), c.WorkOriginID)
				}
				d := decision
				candidate.Decision = &d
			}
			if candidate.Decision != nil && candidate.Decision.Admission != nil {
				continue // a turn took this wake
			}
			if c.JobWake.State == "finished" {
				if candidate.Decision == nil {
					return nil, fmt.Errorf("goal %s child job %s has a finished wake without a boundary decision", g.id(), c.WorkOriginID)
				}
				// Not a continuation, or recorded superseded (finished as obsolete, child_job_wake_obsolete.go;
				// replaced by Resume; or its item ended unadmitted, inbox_binding_end.go): settled.
				if candidate.Decision.Outcome != seam.GoalBoundaryContinueReady ||
					hasSupersededRecovery(g, candidate.Decision.DecisionID) {
					continue
				}
			}
			out = append(out, candidate)
		}
	}
	return out, nil
}

// StartChildJobWake persists the attempt before any callback can create a
// boundary or wake. A started attempt with no boundary may be retried only
// while the caller serializes the exact job and checks this method again.
func (s *Store) StartChildJobWake(ctx context.Context, goalID seam.OpaqueID, target seam.JobTarget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer s.lockGoal(goalID, "start_child_job_wake")()
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return err
	}
	for i := range g.body.Children {
		c := &g.body.Children[i]
		if c.WorkOriginID != target.JobID {
			continue
		}
		if c.Kind != childKindJob || c.JobAttemptID != target.JobAttemptID || c.JobWake == nil {
			return fmt.Errorf("goal child wake identity or disposition unavailable")
		}
		if c.JobWake.State != "pending" && c.JobWake.State != "started" {
			return fmt.Errorf("goal child wake is %s", c.JobWake.State)
		}
		// The goal's own revision is not asked: a progress report moves it and leaves the job's end untold.
		if g.body.State != seam.GoalActive {
			return fmt.Errorf("goal child wake lifecycle changed: the goal is %s, so it gets no wake", g.body.State)
		}
		for _, d := range g.body.Decisions {
			if d.BoundaryCommandID == target.JobID {
				return fmt.Errorf("goal child wake already has a boundary decision; inspect its exact delivery")
			}
		}
		if c.JobWake.State == "started" {
			return nil
		}
		c.JobWake.State = "started"
		return s.save(g)
	}
	return fmt.Errorf("goal child wake job is unavailable")
}

func (s *Store) FinishChildJobWake(ctx context.Context, goalID seam.OpaqueID, target seam.JobTarget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.mutate(goalID, func(g *goal) error {
		if g.body.State == seam.GoalPaused {
			return errNothingToSave
		}
		for i := range g.body.Children {
			c := &g.body.Children[i]
			if c.WorkOriginID != target.JobID {
				continue
			}
			if c.Kind != childKindJob || c.JobAttemptID != target.JobAttemptID || c.JobWake == nil || (c.JobWake.State != "started" && c.JobWake.State != "finished" && c.JobWake.State != "not_required") {
				return fmt.Errorf("goal child wake completion identity changed")
			}
			// not_required: the job's decision was refused (refuseOvertakenChildWake) and that settled the wake.
			if c.JobWake.State != "started" {
				return errNothingToSave
			}
			c.JobWake.State = "finished"
			return nil
		}
		return fmt.Errorf("goal child wake job is unavailable")
	})
	if err == errNothingToSave {
		return nil
	}
	return err
}

// RestoreChildJobWakeBinding joins only the exact prepared wake to the saved
// child decision; the conversation owner rechecks its claim under its lock.
func (s *Store) RestoreChildJobWakeBinding(ctx context.Context, candidate ChildJobWakeCandidate, decisionID, itemID, commandID seam.OpaqueID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if decisionID == "" || itemID == "" || commandID == "" {
		return fmt.Errorf("goal child wake recovery requires exact decision, item and command")
	}
	defer s.lockGoal(candidate.GoalID, "restore_child_job_wake_binding")()
	g, err := s.loadForUpdate(candidate.GoalID)
	if err != nil {
		return err
	}
	// The exact child, attempt and decision below say whose wake this is. The goal's own revision is not asked: a
	// progress report after the wake was prepared moves it, and the wake was then refused forever (gormlin_bugs:221).
	if g.body.PrincipalID != candidate.PrincipalID {
		return fmt.Errorf("goal child wake recovery owner changed")
	}
	if g.body.State != seam.GoalActive {
		return fmt.Errorf("goal child wake recovery lifecycle changed: the goal is %s, so it gets no wake", g.body.State)
	}
	var child *childRecord
	for i := range g.body.Children {
		if g.body.Children[i].WorkOriginID == candidate.Job.JobID {
			child = &g.body.Children[i]
			break
		}
	}
	if child == nil || child.Kind != childKindJob || child.JobAttemptID != candidate.Job.JobAttemptID || child.JobWake == nil || (child.JobWake.State != "started" && child.JobWake.State != "finished") || child.JobWake.GoalRevision != candidate.GoalRevision {
		return fmt.Errorf("goal child wake recovery child identity changed")
	}
	if len(g.body.Decisions) == 0 {
		return fmt.Errorf("goal child wake recovery decision unavailable")
	}
	d := &g.body.Decisions[len(g.body.Decisions)-1]
	if d.DecisionID != decisionID || d.GoalID != candidate.GoalID || d.BoundaryCommandID != candidate.Job.JobID || d.ContinuationCommand != commandID || d.Outcome != seam.GoalBoundaryContinueReady || d.Admission != nil {
		return fmt.Errorf("goal child wake recovery decision changed or was admitted")
	}
	binding := seam.GoalContinuationInboxBinding{GoalID: candidate.GoalID, DecisionID: decisionID, InboxItemID: itemID}
	if d.InboxBinding != nil && *d.InboxBinding != binding {
		return fmt.Errorf("goal child wake recovery binding changed")
	}
	if old, ok := s.ops.binding(itemID); ok && (old.GoalID != candidate.GoalID || old.DecisionID != decisionID) {
		return fmt.Errorf("goal child wake recovery item belongs to another decision")
	}
	if d.InboxBinding == nil {
		d.InboxBinding = &binding
		if err := s.save(g); err != nil {
			return err
		}
	}
	s.ops.putBinding(inboxBinding{GoalID: candidate.GoalID, DecisionID: decisionID, GoalRevision: d.GoalRevision, Command: commandID, InboxItemID: itemID, CreatedAt: time.Now().UTC()})
	return nil
}
