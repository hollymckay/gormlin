package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// childKindJob marks a goal child that is a background command job. Its work
// origin is the job id; JobAttemptID names the exact attempt.
const childKindJob = "command_job"

// ChildJobOutcome is what recording a goal-linked command job's end found.
type ChildJobOutcome struct {
	GoalID            seam.OpaqueID
	PrincipalID       seam.OpaqueID
	ParentOperationID seam.OpaqueID
	State             string
	// Recorded is false when the same terminal state was already recorded.
	Recorded bool
	// Continue is true when the goal is active and its latest boundary parked
	// it on child work, so this end is what lets it continue. Wake says why.
	Continue bool
	Wake     string
}

// LinkGoalChildJobToParentOperation links a background command job to the
// goal of the exact operation whose tool call started it, by the rules a
// spawned child follows: the parent snapshot decides the goal and revision, an
// operation selected without a goal links nothing, and a job already linked
// as another attempt or to another goal is an error, not a relink. A paused
// goal still takes a job that started before the pause and moved to the
// background after it: that is the goal's running work, which Stop must reach.
func (s *Store) LinkGoalChildJobToParentOperation(ctx context.Context, parentOperationID seam.OpaqueID, job seam.JobTarget) (seam.GoalExecutionSnapshot, bool, error) {
	if parentOperationID == "" || job.JobID == "" || job.JobAttemptID == "" {
		return seam.GoalExecutionSnapshot{}, false, fmt.Errorf("goals: exact parent operation and command job required")
	}
	record, finish, err := s.beginCommandJobLink(ctx, job)
	if err != nil {
		return seam.GoalExecutionSnapshot{}, false, err
	}
	defer finish()
	parent, found, added, err := s.linkRecordToParent(ctx, parentOperationID,
		childRecord{WorkOriginID: job.JobID, Kind: childKindJob, JobAttemptID: job.JobAttemptID, startedAt: record.CreatedAt})
	if err != nil || !found {
		return parent, found, err
	}
	if added {
		s.logEvent("goal child job linked", "receipt", true, "goal_id", parent.GoalID, "goal_revision", parent.GoalRevision,
			"job_id", job.JobID, "job_attempt_id", job.JobAttemptID, "origin", job.JobID, "parent_operation_id", parentOperationID)
	}
	return parent, true, nil
}

// RecordGoalChildJobOutcome records a command job's terminal state on the goal
// child it is linked to. found is false when no goal awaits this job.
func (s *Store) RecordGoalChildJobOutcome(ctx context.Context, job seam.JobTarget, state string, observed time.Time) (ChildJobOutcome, bool, error) {
	if job.JobID == "" || job.JobAttemptID == "" || (state != "completed" && state != "failed" && state != "canceled" && state != "interrupted") {
		return ChildJobOutcome{}, false, fmt.Errorf("goals: exact command job and terminal state required")
	}
	if observed.IsZero() {
		observed = time.Now().UTC()
	}
	// A child origin belongs to one goal for good, so the owner is found by a table lookup; the outcome is
	// then recorded on that goal's own fresh read, under its lock.
	id, err := s.childOwner(ctx, job.JobID)
	if err != nil {
		return ChildJobOutcome{}, false, err
	}
	if id == "" {
		return ChildJobOutcome{}, false, nil
	}
	defer s.lockGoal(id, "record_child_job_outcome")()
	g, err := s.loadForUpdate(id)
	if isMissingGoal(err) {
		return ChildJobOutcome{}, false, nil
	}
	if err != nil {
		return ChildJobOutcome{}, false, err
	}
	idx := childIndex(g, job.JobID)
	if idx < 0 {
		return ChildJobOutcome{}, false, nil
	}
	c := &g.body.Children[idx]
	if c.Kind != childKindJob || (job.JobAttemptID != "" && c.JobAttemptID != job.JobAttemptID) {
		return ChildJobOutcome{}, true, fmt.Errorf("goals: child origin %s is not this command job attempt", job.JobID)
	}
	out := ChildJobOutcome{GoalID: g.id(), PrincipalID: g.body.PrincipalID, ParentOperationID: c.ParentOperationID, State: state}
	if g.body.State == seam.GoalPaused {
		s.logEvent("goal child outcome deferred", "goal_id", id, "job_id", job.JobID, "cause", "goal_paused", "effect", "child remains outstanding until resume")
		return out, true, nil
	}
	if c.State != "outstanding" {
		if c.State != state {
			return out, true, fmt.Errorf("goals: command job child already has a different terminal observation")
		}
		return out, true, nil
	}
	c.State, c.ObservedAt = state, observed.UTC()
	out.Continue, out.Wake = childJobWake(g)
	wakeState := "not_required"
	if out.Continue {
		wakeState = "pending"
	}
	c.JobWake = &childJobWakeRecord{GoalRevision: g.revision(), State: wakeState, Reason: out.Wake}
	if err = s.save(g); err != nil {
		return out, true, err
	}
	out.Recorded = true
	s.logEvent("goal child job terminal recorded", "receipt", true, "goal_id", out.GoalID, "job_id", job.JobID,
		"job_attempt_id", c.JobAttemptID, "origin", job.JobID, "parent_operation_id", out.ParentOperationID, "state", state,
		"goal_state", g.body.State, "wake", out.Wake, "outstanding_child_count", outstandingChildCount(g))
	return out, true, nil
}

// childIndex is where the child origin sits in the goal's list, or -1.
func childIndex(g *goal, origin seam.OpaqueID) int {
	for i, c := range g.body.Children {
		if c.WorkOriginID == origin {
			return i
		}
	}
	return -1
}

// childJobWake decides whether a child's end is what continues the goal. Only
// a goal parked by its latest boundary waits for it; a goal with a turn or a
// continuation in flight observes the child at that turn's own boundary.
func childJobWake(g *goal) (bool, string) {
	if g.body.State != seam.GoalActive {
		return false, "goal_" + string(g.body.State)
	}
	n := len(g.body.Decisions)
	if n == 0 || g.body.Decisions[n-1].Outcome != seam.GoalBoundaryAwaitChildren {
		return false, "next_boundary_observes"
	}
	return true, "awaiting_children"
}

// RecordChildJobContinuationFailure blocks a goal whose child job ended but
// whose continuation could not be admitted, so it reads as blocked with the
// cause instead of parked on work that is over. An explicit resume continues it.
func (s *Store) RecordChildJobContinuationFailure(ctx context.Context, goalID, job seam.OpaqueID, cause string) error {
	if goalID == "" || job == "" || cause == "" {
		return fmt.Errorf("goals: exact goal, command job and continuation failure required")
	}
	var revision uint64
	err := s.mutate(goalID, func(g *goal) error {
		if g.body.State != seam.GoalActive {
			return errNothingToSave
		}
		at := time.Now().UTC()
		obs := seam.GoalContinuationObservation{GoalID: goalID, GoalRevision: g.revision(), BoundaryCommandID: job, ObservedAt: at}
		recordBoundaryState(g, obs, seam.GoalContinuationDecision{GoalID: goalID, GoalRevision: g.revision(), RecordedAt: at},
			seam.GoalBlocked, &seam.GoalBlocker{Kind: "continuation_failed", Cause: cause})
		revision = g.revision()
		return nil
	})
	if err == errNothingToSave {
		return nil
	}
	if err == nil {
		logGoalLine(s.log, "goal child job continuation failed", seam.GoalActive, seam.GoalBlocked, "goal_id", goalID, "goal_revision", revision,
			"job_id", job, "from_state", seam.GoalActive, "state", seam.GoalBlocked, "blocker_kind", "continuation_failed", "blocker_cause", cause,
			"effect", "goal blocked until the operator resumes it")
	}
	return err
}

// childJobBoundary reports whether a decision is the continuation boundary a
// command job child's end recorded (its BoundaryCommandID is the job id).
func childJobBoundary(g *goal, d seam.GoalContinuationDecision) bool {
	if d.Outcome != seam.GoalBoundaryContinueReady && d.Outcome != seam.GoalBoundaryJoinInbox {
		return false
	}
	for _, c := range g.body.Children {
		if c.Kind == childKindJob && c.WorkOriginID == d.BoundaryCommandID {
			return true
		}
	}
	return false
}

// OutstandingChildJobs lists every command job a goal still awaits, for the
// restart pass that resolves jobs which ended while no observer was composed.
func (s *Store) OutstandingChildJobs(ctx context.Context) ([]seam.JobTarget, error) {
	goals, err := s.recovering(ctx, oweCommand, "children")
	if err != nil {
		return nil, err
	}
	// An outstanding terminal parent is already known by ID. Its outcome
	// callback must not depend on a secondary lookup hint surviving restore.
	for _, g := range goals {
		if goalEnded(g) {
			if err := s.indexOne(ctx, g.id()); err != nil {
				return nil, err
			}
		}
	}
	return outstandingTargets(goals, nil)
}

// WorkingChildJobs is the restart path before continuations are admitted.
// The independent wake watcher also reconciles terminal parents.
func (s *Store) WorkingChildJobs(ctx context.Context) ([]seam.JobTarget, error) {
	if err := s.indexWorking(ctx); err != nil {
		return nil, err
	}
	return outstandingTargets(s.unfinished())
}
func outstandingTargets(goals []*goal, err error) ([]seam.JobTarget, error) {
	if err != nil {
		return nil, err
	}
	var out []seam.JobTarget
	for _, g := range goals {
		if g.body.State == seam.GoalPaused {
			continue
		}
		for _, c := range g.body.Children {
			if c.Kind == childKindJob && c.State == "outstanding" {
				out = append(out, seam.JobTarget{JobID: c.WorkOriginID, JobAttemptID: c.JobAttemptID})
			}
		}
	}
	return out, nil
}

// ChildJobOrigins returns the work origins of a goal's command job children.
func (s *Store) ChildJobOrigins(ctx context.Context, goalID seam.OpaqueID) (map[seam.OpaqueID]bool, error) {
	job, err := s.readJob(goalID)
	if err != nil {
		return nil, err
	}
	g, err := s.selected(ctx, job, "children")
	if err != nil {
		return nil, err
	}
	out := map[seam.OpaqueID]bool{}
	for _, c := range g.body.Children {
		if c.Kind == childKindJob {
			out[c.WorkOriginID] = true
		}
	}
	return out, nil
}

// stillOutstanding drops from a boundary observation the child origins the
// goal file already records as ended: an observation read from an older view
// must not park the goal on work that has finished. Origins the file does not
// hold are kept. It returns the kept origins and how many it dropped.
func stillOutstanding(g *goal, origins []seam.OpaqueID) ([]seam.OpaqueID, int) {
	if len(origins) == 0 {
		return origins, 0
	}
	ended := map[seam.OpaqueID]bool{}
	for _, c := range g.body.Children {
		if c.State != "outstanding" {
			ended[c.WorkOriginID] = true
		}
	}
	out := make([]seam.OpaqueID, 0, len(origins))
	for _, o := range origins {
		if !ended[o] {
			out = append(out, o)
		}
	}
	return out, len(origins) - len(out)
}

func outstandingChildCount(g *goal) int {
	n := 0
	for _, c := range g.body.Children {
		if c.State == "outstanding" {
			n++
		}
	}
	return n
}
