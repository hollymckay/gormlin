package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// applyMove attaches a goal to another conversation of the same agent: the
// conversation becomes the goal's target, so its next turns, wakes and Jobs
// view follow it there. A goal follows its chat across compactions on its own;
// a move is for putting it on a chat the person picks. The goal keeps its
// state; the runtime then lets the usual Resume path decide what runs next
// (goalruntime ApplyGoal). The caller holds s.cross.create and the goal lock.
func (s *Store) applyMove(ctx context.Context, g *goal, command *seam.GoalCommand, caller seam.GoalCommandContext) (seam.OpaqueID, error) {
	if caller.PrincipalID == "" || g.body.PrincipalID != caller.PrincipalID {
		return "", refuse(seam.CodeJobMissing, "goals: goal %s does not exist", g.id())
	}
	if caller.Actor == seam.GoalActorPrimaryAgent && g.body.StandingAgentID != caller.StandingAgentID {
		return "", refuse(seam.CodeJobInvalid, "goals: this goal belongs to another agent; only its own agent or the operator may move it")
	}
	if _, _, err := applyState(*command, g.body.State, ""); err != nil {
		return "", err
	}
	if s.resolver == nil {
		return "", fmt.Errorf("goals: conversation target resolver unavailable")
	}
	standing := g.body.StandingAgentID
	// The chosen chat's live end: a chat that was continued legacy-style lands on its newest successor.
	resolved, err := s.resolver.ResolveGoalTarget(ctx, g.body.PrincipalID, standing,
		seam.ConversationCoordinate{ConversationID: command.MoveTo, StandingAgentID: standing})
	if err != nil {
		return "", refuse(seam.CodeConversationMissing, "goals: the goal can move only to an open chat of %s; %s could not be used: %v", standing, command.MoveTo, err)
	}
	destination := resolved.Current
	if destination.StandingAgentID != standing {
		return "", refuse(seam.CodeJobInvalid, "goals: the goal can move only to a chat of %s", standing)
	}
	if err = s.refuseOccupiedChat(ctx, g, resolved); err != nil {
		return "", err
	}
	from := g.body.Original
	if current, e := s.resolveTarget(ctx, g.body.PrincipalID, standing, g.body.Original); e == nil {
		from = current.Current
	}
	for _, id := range []seam.OpaqueID{g.body.Original.ConversationID, from.ConversationID} {
		if id != destination.ConversationID && !g.movedFrom(id) {
			g.body.MovedFrom = append(g.body.MovedFrom, id)
		}
	}
	g.body.Original = destination
	g.body.Spec.Target.Original = destination
	g.body.Spec.Target.StandingAgentID = standing
	normalizeSpecTarget(&g.body.Spec, g.body.PrincipalID)
	command.Reason = fmt.Sprintf("moved from conversation %s to %s", from.ConversationID, destination.ConversationID)
	return from.ConversationID, nil
}

func (s *Store) recordSavedMove(ctx context.Context, receipt seam.GoalReceipt, from seam.OpaqueID, to seam.ConversationCoordinate) {
	s.logEvent("goal moved", "receipt", true, "goal_id", receipt.GoalID, "command_id", receipt.CommandID, "receipt_id", receipt.ReceiptID, "actor", receipt.Actor,
		"from_conversation_id", from, "to_conversation_id", to.ConversationID,
		"to_head_id", to.HeadID, "to_generation", to.Generation, "state", receipt.State)
	s.inheritMovedChatModel(ctx, receipt.GoalID, receipt.CommandID, from, to.ConversationID)
}

func (g *goal) movedFrom(conversation seam.OpaqueID) bool {
	for _, id := range g.body.MovedFrom {
		if id == conversation {
			return true
		}
	}
	return false
}

// GoalMovedFrom reports whether the goal was moved away from the conversation:
// a turn that conversation still ran for the goal hands its next turn on to
// the goal's new chat.
func (s *Store) GoalMovedFrom(goalID, conversation seam.OpaqueID) bool {
	if s == nil || goalID == "" || conversation == "" {
		return false
	}
	g, err := s.loadForUpdate(goalID)
	return err == nil && g.movedFrom(conversation)
}

// refuseOccupiedChat keeps one unfinished goal per chat, as create does.
func (s *Store) refuseOccupiedChat(ctx context.Context, moving *goal, destination seam.GoalTarget) error {
	all, err := s.unfinished()
	if err != nil {
		return err
	}
	for _, other := range all {
		if other.id() == moving.id() || other.body.State == seam.GoalCompleted || other.body.State == seam.GoalStopped ||
			other.body.StandingAgentID != destination.StandingAgentID {
			continue
		}
		existing, err := s.resolveTarget(ctx, other.body.PrincipalID, other.body.StandingAgentID, other.body.Original)
		if err != nil {
			continue // a goal whose own chat cannot be read does not occupy this one
		}
		if goalChainsOverlap(destination, existing) {
			return seam.TypedError{Code: seam.CodeGoalActiveExists, Message: fmt.Sprintf(
				"that chat already has goal %s (%s); finish or stop it before moving another goal there",
				other.id(), other.body.State)}
		}
	}
	return nil
}
