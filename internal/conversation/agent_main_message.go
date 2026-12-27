package conversation

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const agentMainMessageProducer = "agent.message_main"

func (s *Store) SendMainMessage(ctx, lifetime context.Context, principal, sender, target seam.OpaqueID, text, urgency string) (seam.InboxItem, error) {
	var item seam.InboxItem
	revision, prepared, err := s.prepareCurrentAgentDefinition(ctx, target)
	if err != nil {
		return item, err
	}
	definition, err := s.verifyAgentDefinition(ctx, revision, target, prepared)
	if err != nil {
		return item, err
	}
	if definition != nil {
		if !definition.Enabled {
			return item, catalogError(seam.CodeAgentDisabled, "agent_disabled", "The target standing agent is disabled.")
		}
		if !definition.Standing && target != seam.StandingAgentID {
			return item, catalogError(seam.CodeAgentUnavailable, "agent_not_standing", "The target is not a standing agent.")
		}
	}
	route, err := s.ReadAgentRoute(ctx, target)
	if err != nil {
		var failure seam.TypedError
		if errors.As(err, &failure) && failure.UnderlyingCause.Type == "agent_route_missing" {
			failure.Message = "This agent has no Main. Select one of its conversations in Chat and choose Make Main, or create one in Admin → Standing agents."
			return item, failure
		}
		return item, err
	}
	name := string(sender)
	if senderDefinition, err := s.verifyAgentDefinition(ctx, revision, sender, nil); err == nil && senderDefinition != nil && senderDefinition.DisplayName != "" {
		name = senderDefinition.DisplayName
	} else if sender == seam.StandingAgentID {
		name = "Prime"
	}
	meta := &seam.InboxAgentMessage{SenderID: sender, SenderName: name, TargetID: target, Urgency: urgency}
	// Serialize with archive and context rollover while the common wake path
	// persists the destination's queue record and publishes the runnable item.
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(route.Target.ConversationID))
	if err != nil {
		return item, err
	}
	defer lease.Release()
	commandID := seam.NewOpaqueID()
	identity := seam.WorkProducerIdentity{Kind: agentMainMessageProducer, ResourceID: commandID,
		PrincipalID: principal, StandingAgentID: target, ConversationID: route.Target.ConversationID}
	producer, err := s.NewWorkProducer(lifetime, identity, func(context.Context, seam.WorkProducerIdentity, int64) error { return nil })
	if err != nil {
		return item, err
	}
	wake, err := s.AdmitInboxWake(ctx, producer, seam.WakeCreateCommand{CommandID: commandID, ProducerRevision: 1,
		Source: route.Target, Destination: route.Target, ExpectedConfigRevision: revision, Input: seam.TextContent(text),
		InboxOrigin: seam.InboxOriginAgent, InboxSourceRef: "standing agent " + string(sender), InboxAgentMessage: meta})
	if err != nil {
		return item, err
	}
	return seam.InboxItem{ItemID: wake.WorkOriginID, ConversationID: wake.Destination.ConversationID,
		CreatedAt: wake.CreatedAt, AgentMessage: meta}, nil
}

// mainOwner is the agent whose Main an item was sent to: an agent message or a
// hold notice goes to the chat that is its Main when it is read (followMain).
func mainOwner(item seam.InboxItem) seam.OpaqueID {
	if item.DAGHold != nil {
		return item.DAGHold.OwnerID
	}
	if item.AgentMessage != nil {
		return item.AgentMessage.TargetID
	}
	return ""
}

// followMain moves what still waits in an agent's former Main, in one
// conversation or, with none named, in all of them, to its current Main.
func (s *Store) followMain(ctx context.Context, conversation seam.OpaqueID) (err error) {
	f := s.flight()
	f.mu.Lock()
	var waiting []seam.InboxItem
	for _, r := range f.inbox {
		if mainOwner(r.item) != "" && r.item.State == seam.InboxStatePending && (conversation == "" || r.item.ConversationID == conversation) {
			waiting = append(waiting, r.item)
		}
	}
	f.mu.Unlock()
	for _, item := range waiting {
		err = errors.Join(err, s.moveToMain(ctx, item))
	}
	return err
}

func (s *Store) moveToMain(ctx context.Context, item seam.InboxItem) error {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	for {
		main, err := hub.route(string(mainOwner(item)))
		if errors.Is(err, errNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		to := s.rolloverTarget(ctx, main.conversation) // a rollover may have continued Main
		if to == item.ConversationID {
			return nil
		}
		// The leases keep both chats from being archived or rolled over.
		lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(item.ConversationID), string(to))
		if err != nil {
			return err
		}
		if now, err := hub.route(string(mainOwner(item))); err == nil && now.conversation == main.conversation {
			defer lease.Release()
			return s.moveWaitingItem(ctx, item.ItemID, item.ConversationID, to)
		}
		lease.Release() // Main moved again
	}
}

// moveWaitingItem keeps the item and its id; its queue line names the new chat.
func (s *Store) moveWaitingItem(ctx context.Context, id, from, to seam.OpaqueID) error {
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.inbox[id]
	if r == nil || r.mutating || r.claim != nil || r.rehome != nil || r.item.State != seam.InboxStatePending || r.item.ConversationID != from {
		return nil // taken, or being changed: the next gather looks again
	}
	item := r.item
	item.ConversationID = to
	var sequence int64
	var visible func()
	err := inboxMutationIO(f, r, func() (err error) {
		if sequence, visible, err = s.reserveWakeVisibility(ctx, to); err == nil && r.durable {
			err = s.requeueQueueLog(replayQueueLine(item, r.replay))
		}
		return err
	})
	if err == nil {
		r.item.ConversationID = to
		if wake := f.wakes[id]; wake != nil {
			wake.queueSequence = sequence
		}
		notifyStateContext(ctx, seam.StateTopicConversationInbox, string(from), 0)
	}
	finishRehomeVisibilityLocked(f, visible)
	return err
}

func (s *Store) logAgentMainDelivery(item seam.InboxItem, batchSize int) {
	meta := item.AgentMessage
	audit := s.log.With("module", "conversation", "receipt", true, "sender_id", meta.SenderID, "target_id", meta.TargetID,
		"conversation_id", item.ConversationID, "item_id", item.ItemID, "operation_id", item.OperationID, "batch_size", batchSize)
	switch item.State {
	case seam.InboxStateDelivered:
		audit.Info("conversation.inbox.agent_message_delivered")
	case seam.InboxStateFailed, seam.InboxStateCancelled:
		audit.Warn("conversation.inbox.agent_message_refused", "cause", item.Cause)
	}
}
