package goals

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// InboxLifecycleCause reports whether an exact, host-bound goal wake is still
// eligible for delivery. Conversation owns changing the pending inbox row.
func (s *Store) InboxLifecycleCause(ctx context.Context, item seam.InboxItem) (string, error) {
	if item.Origin != "goal" || item.EditedBy != "" {
		return "", nil
	}
	binding, bound := s.ops.binding(item.ItemID)
	if !bound {
		return "goal_lifecycle_binding_unavailable", nil
	}
	g, err := s.loadForUpdate(binding.GoalID)
	if err != nil {
		return "", err
	}
	var decision *seam.GoalContinuationDecision
	for i := range g.body.Decisions {
		if g.body.Decisions[i].DecisionID == binding.DecisionID {
			decision = &g.body.Decisions[i]
		}
	}
	principal, standing, original := g.body.PrincipalID, g.body.StandingAgentID, g.body.Original
	if decision == nil || decision.Target.StandingAgentID != standing || decision.Target.Original != original {
		return "goal_lifecycle_binding_unavailable", nil
	}
	target, err := s.resolveTarget(ctx, principal, standing, original)
	if err != nil || !goalInboxConversationOnChain(item.ConversationID, standing, target) {
		return "goal_lifecycle_binding_unavailable", nil
	}
	switch g.body.State {
	case seam.GoalActive:
		return "", nil
	case seam.GoalPaused, seam.GoalStopped, seam.GoalBlocked, seam.GoalBudgetExhausted, seam.GoalCompleted:
		return "goal_lifecycle_" + string(g.body.State), nil
	default:
		return "goal_lifecycle_unavailable", nil
	}
}

func goalInboxConversationOnChain(conversationID, standing seam.OpaqueID, target seam.GoalTarget) bool {
	if target.Original.ConversationID == conversationID && target.Original.StandingAgentID == standing {
		return true
	}
	for _, link := range target.SuccessorLinks {
		if link.Predecessor.StandingAgentID != standing || link.Successor.StandingAgentID != standing {
			return false
		}
		if link.Successor.ConversationID == conversationID {
			return true
		}
	}
	return false
}
