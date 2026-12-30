package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// refuseSecondGoal enforces one goal that is not completed or stopped per
// conversation for an agent's create: the agent revises or completes the
// existing goal instead. The caller holds the create lock (s.cross.create), so two creates for one
// conversation cannot both pass this check.
func (s *Store) refuseSecondGoal(ctx context.Context, spec seam.GoalSpec, principal seam.OpaqueID) error {
	all, err := s.unfinished()
	if err != nil {
		return err
	}
	for _, g := range all {
		if g.body.State == seam.GoalCompleted || g.body.State == seam.GoalStopped {
			continue
		}
		if g.body.StandingAgentID != spec.Target.StandingAgentID {
			continue
		}
		same := g.body.Original.ConversationID == spec.Target.Original.ConversationID
		if !same {
			candidate, err := s.resolveTarget(ctx, principal, spec.Target.StandingAgentID, spec.Target.Original)
			if err != nil {
				return fmt.Errorf("resolve candidate goal target: %w", err)
			}
			existing, err := s.resolveTarget(ctx, g.body.PrincipalID, g.body.StandingAgentID, g.body.Original)
			if err != nil {
				return fmt.Errorf("resolve existing goal %s target: %w", g.id(), err)
			}
			// Compare the whole committed chain: a new successor can commit
			// between these two reads, so their current endpoints can differ.
			same = goalChainsOverlap(candidate, existing)
		}
		if same {
			s.log.Info("goal create refused: conversation already has a goal", "module", "goals", "existing_goal_id", g.id(),
				"state", g.body.State, "conversation_id", spec.Target.Original.ConversationID)
			return seam.TypedError{Code: seam.CodeGoalActiveExists, Message: fmt.Sprintf(
				"this conversation already has goal %s (%s, revision %d, objective %q); revise or complete that goal instead of creating another",
				g.id(), g.body.State, g.revision(), g.body.Spec.Objective)}
		}
	}
	return nil
}

func goalChainsOverlap(a, b seam.GoalTarget) bool {
	ids := map[seam.OpaqueID]bool{a.Original.ConversationID: true, a.Current.ConversationID: true}
	for _, link := range a.SuccessorLinks {
		ids[link.Predecessor.ConversationID] = true
		ids[link.Successor.ConversationID] = true
	}
	if ids[b.Original.ConversationID] || ids[b.Current.ConversationID] {
		return true
	}
	for _, link := range b.SuccessorLinks {
		if ids[link.Predecessor.ConversationID] || ids[link.Successor.ConversationID] {
			return true
		}
	}
	return false
}
