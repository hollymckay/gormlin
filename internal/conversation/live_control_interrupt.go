package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// SteerAllowed refuses, with the reason, an actor who may not steer the target
// operation. The person may steer any; an agent only a child conversation.
func (s *Store) SteerAllowed(ctx context.Context, actor seam.LiveControlActor, operation seam.OpaqueID) error {
	if err := authorizeLiveControlActor(ctx, actor); err != nil || actor.Endpoint != nil {
		return err
	}
	accepted, _, err := readAcceptedDispatch(ctx, operation)
	if err != nil {
		return err
	}
	child, err := s.childConversation(ctx, accepted.ConversationID)
	if err == nil && !child {
		err = admissionConflict(seam.CauseSteerNotAllowed, "The steer was not sent: an agent may steer only a worker or a subagent, and this operation runs in a conversation of its own.")
	}
	return err
}

// PersonWaits reports whether a message the person typed, or an agent's steer,
// waits in this conversation for the operation's next tool boundary, by the same
// rules PrepareInboxTurnScoped takes it there. A command the agent waits on moves
// to the background for it (jobcontrol.SetInputWaiting).
func (s *Store) PersonWaits(ctx context.Context, conversation, operation seam.OpaqueID, scope seam.InboxScope) bool {
	_, origin, _ := readAcceptedDispatch(ctx, operation)
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	items := f.withoutNextTurnSteers(itemsOf(f.pendingOrdered(conversation)), operation, taskOriginOf(origin))
	for _, item := range scope.InScope(items) {
		if item.Origin == seam.InboxOriginOperator || item.IsAgentSteer() {
			return true
		}
	}
	return false
}
