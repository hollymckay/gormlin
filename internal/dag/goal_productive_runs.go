package dag

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadGoalDAGRuns observes every unfinished Jobs run whose file records this
// Goal (stamped at submission, see recordRunGoal), and every running one its
// agent started in the Goal's chat outside any goal. There is intentionally no
// page limit: omission could continue early.
func (s *Store) ReadGoalDAGRuns(ctx context.Context, q seam.GoalDAGRunQuery) ([]seam.GoalDAGRunObservation, error) {
	if s == nil || q.GoalID == "" || q.StandingAgentID == "" {
		return nil, invalid("goal_runs_scope", "The exact selected Goal is required.")
	}
	var out []seam.GoalDAGRunObservation
	var skipped []seam.OpaqueID
	err := s.readAll(func(all []*runRow) error {
		for _, r := range all {
			if r.goal.GoalID != q.GoalID && !runningInGoalChat(r, q) || terminalGoalDAGRun(r.goal.State) {
				continue
			}
			if r.heldOnly {
				// Every unfinished task waits for this goal to be resumed. Counting the run as
				// running work would make the Resume wait for the run and the run wait for
				// the Resume.
				skipped = append(skipped, r.RunID)
				continue
			}
			observed := r.goal
			if r.goalErr != nil {
				return r.goalErr
			}
			observed.GoalOwnerStandingAgentID = q.StandingAgentID
			out = append(out, observed)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, id := range skipped {
		s.log.Info("DAG run not counted as running work: its tasks wait for the goal", "module", "dag", "receipt", true, "goal_id", q.GoalID,
			"run_id", id, "cause", seam.CauseGoalNotActive, "effect", "the goal does not wait on this run; its held tasks start when the goal is active")
	}
	s.log.Debug("goal DAG runs read", "module", "dag", "goal_id", q.GoalID, "outstanding", len(out))
	return out, nil
}

// runningInGoalChat is true for a run the Goal's agent started in the Goal's own
// chat while no goal was active there, so it carries no goal: its end wakes that
// chat, and a goal resumed meanwhile would continue turn after turn until then
// (gormlin_bugs:198). A held run ends by itself only when somebody acts, so it
// is not waited for. Stop on the Goal leaves such a run alone.
func runningInGoalChat(r *runRow, q seam.GoalDAGRunQuery) bool {
	return r.goal.GoalID == "" && r.goal.CallerOperationID != "" && r.State != "held" &&
		r.Parent.StandingAgentID == q.StandingAgentID && slices.Contains(q.TargetConversationIDs, r.Parent.ConversationID)
}

// ReadGoalDAGRunsForStop reads retained unfinished runs directly. A run held
// for the goal is still stopped, and a cold Stop need not open the full registry.
func (s *Store) ReadGoalDAGRunsForStop(ctx context.Context, q seam.GoalDAGRunQuery) ([]seam.GoalDAGRunObservation, error) {
	if s == nil || q.GoalID == "" || q.StandingAgentID == "" || q.PrincipalID == "" {
		return nil, invalid("goal_runs_scope", "The exact selected Goal is required.")
	}
	jobs, err := s.jobs()
	if err != nil {
		return nil, err
	}
	envelopes, err := jobs.ListActiveEnvelopes(kindDAG)
	if err != nil {
		return nil, err
	}
	var out []seam.GoalDAGRunObservation
	var failures error
	for _, envelope := range envelopes {
		if envelope.State == jobfiles.StateInterrupted {
			continue
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		job, err := jobs.ReadActiveExact(envelope.ID)
		if jobfiles.IsMissing(err) {
			continue
		}
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		run, err := decodeRun(job)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if run.GoalID != q.GoalID || run.Principal != string(q.PrincipalID) || terminalGoalDAGRun(run.State) {
			continue
		}
		observed, err := goalRunObservation(run, q.StandingAgentID)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		out = append(out, observed)
	}
	return out, failures
}

func goalRunObservation(r *runDoc, standing seam.OpaqueID) (seam.GoalDAGRunObservation, error) {
	stamp, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
	if err != nil {
		err = invalid("goal_runs_created_at", "A Jobs run for this Goal has an invalid creation time.")
	}
	return seam.GoalDAGRunObservation{RunID: r.RunID, CallerOperationID: seam.OpaqueID(r.CallerOperationID),
		CallerToolCallID: seam.OpaqueID(r.CallerToolCallID), PrincipalID: seam.OpaqueID(r.Principal),
		ParentConversationID: r.Parent.ConversationID, CallerStandingAgentID: r.Parent.StandingAgentID,
		GoalOwnerStandingAgentID: standing, State: r.State, Revision: r.Revision,
		CreatedAt: stamp.UTC(), GoalID: r.GoalID, GoalRevision: r.GoalRevision}, err
}

func terminalGoalDAGRun(state string) bool {
	switch state {
	case "completed", "failed", "cancelled", "interrupted":
		return true
	default:
		return false
	}
}

// ListGoalRuns returns every Jobs run whose file records this Goal, running and
// finished, newest first. The list is bounded by limit (callers pass
// seam.MaxGoalRuns); more reports that older runs were left out. This is a
// display read only: the continuation decision uses ReadGoalDAGRuns.
func (s *Store) ListGoalRuns(ctx context.Context, goalID seam.OpaqueID, limit int) ([]seam.GoalRunRef, bool, error) {
	if s == nil || goalID == "" || limit < 1 {
		return nil, false, invalid("goal_runs_scope", "The exact selected Goal and a positive limit are required.")
	}
	var found []seam.GoalRunRef
	err := s.readHistory(func(all []*runRow) error {
		for i := len(all) - 1; i >= 0; i-- { // oldest first
			r := all[i]
			if r.goal.GoalID != goalID {
				continue
			}
			found = append(found, seam.GoalRunRef{RunID: r.RunID, Title: r.Title, State: r.goal.State, CreatedAt: r.CreatedAt.UTC(), Tagged: r.tagged})
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	more := len(found) > limit
	if more {
		found = found[:limit]
	}
	s.log.Debug("goal runs listed", "module", "dag", "goal_id", goalID, "returned", len(found), "more", more, "limit", limit)
	return found, more, nil
}

var _ seam.GoalDAGRunReader = (*Store)(nil)
var _ seam.GoalRunLister = (*Store)(nil)
