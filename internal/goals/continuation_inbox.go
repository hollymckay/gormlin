package goals

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// BindGoalContinuationInbox records which inbox item carries a continuation
// decision. The item index lives in process memory with the inbox itself; the
// decision keeps its own copy of the binding as history.
func (s *Store) BindGoalContinuationInbox(ctx context.Context, binding seam.GoalContinuationInboxBinding) error {
	if binding.GoalID == "" || binding.DecisionID == "" || binding.InboxItemID == "" {
		return fmt.Errorf("goals: exact goal continuation and inbox item are required")
	}
	defer s.lockGoal(binding.GoalID, "bind_continuation_inbox")()
	g, err := s.loadForUpdate(binding.GoalID)
	if err != nil {
		return err
	}
	idx := -1
	for i := range g.body.Decisions {
		if g.body.Decisions[i].DecisionID == binding.DecisionID {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("goals: goal %s has no continuation decision %s", binding.GoalID, binding.DecisionID)
	}
	decision := g.body.Decisions[idx]
	if decision.Outcome != seam.GoalBoundaryContinueReady || decision.ContinuationCommand == "" {
		return fmt.Errorf("goals: only an admitted continuation decision can own a new inbox item")
	}
	if decision.InboxBinding != nil {
		if *decision.InboxBinding == binding {
			return nil
		}
		return fmt.Errorf("goals: continuation decision already has a different inbox item")
	}
	if g.body.State != seam.GoalActive || s.goalStopping(g.id()) {
		return fmt.Errorf("%w: %s", ErrContinuationInactive, g.body.State)
	}
	// Reserve the item before the save so the check and the claim are one step even across goals; a failed
	// save gives the item back.
	reserved := inboxBinding{GoalID: binding.GoalID, DecisionID: binding.DecisionID, GoalRevision: decision.GoalRevision,
		Command: decision.ContinuationCommand, InboxItemID: binding.InboxItemID, CreatedAt: time.Now().UTC()}
	if other, taken := s.ops.reserveBinding(reserved); taken {
		if other.DecisionID == binding.DecisionID {
			return nil
		}
		return fmt.Errorf("goals: inbox item is already bound to another goal decision")
	}
	g.body.Decisions[idx].InboxBinding = &binding
	if err = s.save(g); err != nil {
		s.ops.dropBinding(binding.InboxItemID, binding.DecisionID)
		return err
	}
	return nil
}

func (s *Store) GoalForContinuationInboxItem(ctx context.Context, itemID seam.OpaqueID) (seam.GoalInboxAttribution, bool, error) {
	if itemID == "" {
		return seam.GoalInboxAttribution{}, false, fmt.Errorf("goals: exact inbox item id required")
	}
	b, ok := s.ops.binding(itemID)
	if !ok {
		return seam.GoalInboxAttribution{}, false, nil
	}
	return seam.GoalInboxAttribution{GoalID: b.GoalID, DecisionID: b.DecisionID, CausalGoalRevision: b.GoalRevision,
		ContinuationCommandID: b.Command, InboxItemID: b.InboxItemID}, true, nil
}

func (s *Store) ListPendingGoalContinuationInboxes(ctx context.Context, principal, standing seam.OpaqueID, limit int) ([]seam.GoalContinuationInboxBinding, error) {
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 {
		return nil, fmt.Errorf("goals: pending continuation page must be 1..100")
	}
	bindings := s.ops.allBindings()
	pending := make([]inboxBinding, 0, len(bindings))
	for _, b := range bindings {
		g, err := s.loadForUpdate(b.GoalID)
		if err != nil || g.body.StandingAgentID != standing {
			continue
		}
		admitted := false
		for _, d := range g.body.Decisions {
			if d.DecisionID == b.DecisionID {
				admitted = d.Admission != nil
			}
		}
		if !admitted {
			pending = append(pending, b)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if !pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].CreatedAt.Before(pending[j].CreatedAt)
		}
		return pending[i].InboxItemID < pending[j].InboxItemID
	})
	if len(pending) > limit {
		pending = pending[:limit]
	}
	out := make([]seam.GoalContinuationInboxBinding, 0, len(pending))
	for _, b := range pending {
		out = append(out, seam.GoalContinuationInboxBinding{GoalID: b.GoalID, DecisionID: b.DecisionID, InboxItemID: b.InboxItemID})
	}
	return out, nil
}
