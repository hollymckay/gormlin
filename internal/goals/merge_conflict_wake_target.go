package goals

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadMergeConflictWakeTarget resolves the exact attributed goal owner.
// Receipt recovery can read an inactive goal; runnable admission requires an
// active goal, including while Stop is acting before its state is saved.
func (s *Store) ReadMergeConflictWakeTarget(ctx context.Context, principal, goalID seam.OpaqueID, requireActive bool) (seam.GoalTarget, error) {
	if principal == "" || goalID == "" {
		return seam.GoalTarget{}, mergeWakeTargetRefusal("merge_wake_goal_identity_missing")
	}
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return seam.GoalTarget{}, err
	}
	if g.body.PrincipalID != principal {
		return seam.GoalTarget{}, mergeWakeTargetRefusal("merge_wake_goal_principal_mismatch")
	}
	if requireActive {
		if err := s.checkMergeWakeGoalState(g); err != nil {
			return seam.GoalTarget{}, err
		}
	}
	target, err := s.resolveTarget(ctx, principal, g.body.StandingAgentID, g.body.Original)
	if err != nil {
		return seam.GoalTarget{}, err
	}
	if target.PrincipalID != principal {
		return seam.GoalTarget{}, mergeWakeTargetRefusal("merge_wake_goal_principal_mismatch")
	}
	if requireActive {
		latest, err := s.loadForUpdate(goalID)
		if err != nil {
			return seam.GoalTarget{}, err
		}
		if latest.body.PrincipalID != principal || latest.body.Original != target.Original || latest.body.StandingAgentID != target.StandingAgentID {
			return seam.GoalTarget{}, mergeWakeTargetRefusal("merge_wake_goal_owner_changed")
		}
		if err := s.checkMergeWakeGoalState(latest); err != nil {
			return seam.GoalTarget{}, err
		}
	}
	return target, nil
}

func (s *Store) checkMergeWakeGoalState(g *goal) error {
	if s.goalStopping(g.id()) {
		return mergeWakeTargetRefusal("merge_wake_goal_stopping")
	}
	if g.body.State != seam.GoalActive {
		return seam.GoalNotActiveHold(g.id(), g.body.State)
	}
	return nil
}

func mergeWakeTargetRefusal(kind string) error {
	return seam.TypedError{Code: seam.CodeRouteUnavailable, Phase: seam.PhaseRouting,
		Retryability: seam.RetryCauseDependent, Message: "The attributed goal cannot receive a DAG merge wake.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/goals", Type: kind}}
}
