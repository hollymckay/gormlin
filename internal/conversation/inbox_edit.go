package conversation

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) EditInbox(ctx context.Context, cmd seam.InboxMutation, remove bool) (seam.InboxItem, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(cmd.ConversationID))
	if err != nil {
		return seam.InboxItem{}, err
	}
	defer lease.Release()
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.inbox[cmd.ItemID]
	if !ok || r.item.ConversationID != cmd.ConversationID {
		return seam.InboxItem{}, inboxNotQueued()
	}
	if r.mutating {
		return r.item, inboxClaimInProgress()
	}
	// The person's own message can always be removed or edited. A claim that
	// failed is released here; one still being written is left to notice the
	// change and give the item up (inbox_claim_attempt.go validates it).
	if r.claim != nil && inboxClaimStuck(r.claim) {
		s.releaseStuckInboxClaimLocked(ctx, f, r.claim)
	}
	item := r.item
	if r.rehome != nil {
		return item, inboxRehomeStatus(r.rehome)
	}
	if item.State != "pending" && !(remove && item.State == "failed") {
		if remove {
			return item, admissionConflict("inbox_already_prepared", "This message was already handed to the model, so it cannot be taken back. It stays as sent.")
		}
		return item, admissionConflict("inbox_already_prepared", "This message was already handed to the model, so it cannot be changed. It stays as sent.")
	}
	if r.claim != nil {
		s.log.Info("conversation.inbox.changed_during_claim", "module", "conversation", "conversation_id", item.ConversationID, "item_id", item.ItemID,
			"claim_id", r.claim.id, "remove", remove, "effect", "the claim in progress gives this item up")
	}
	if cmd.ExpectedRevision != item.Revision {
		if !remove {
			return item, admissionConflict("inbox_item_changed", "This message changed while you were editing it. Your draft is retained; review the current message before saving again.")
		}
		// Removing does not depend on the revision the person last saw.
		if cmd.ExpectedRevision != 0 {
			s.log.Info("conversation.inbox.remove_revision_ignored", "module", "conversation", "conversation_id", item.ConversationID, "item_id", item.ItemID,
				"given_revision", cmd.ExpectedRevision, "current_revision", item.Revision)
		}
	}
	state := seam.InboxStatePending
	if remove {
		state = seam.InboxStateRemoved
	} else {
		if !inboxHasContent(cmd.Content) {
			return item, admissionProtocol("inbox_empty", "A pending message needs text or an image.")
		}
		item.Content = cmd.Content
		item.EditedBy = cmd.Endpoint.PrincipalID
		// The operator's text replaces the published child result; the card
		// would describe content the parent no longer receives.
		dropped := item.ChildResult != nil
		item.ChildResult = nil
		if dropped {
			s.log.Info("conversation.inbox.child_result_marker_dropped", "module", "conversation", "conversation_id", item.ConversationID, "item_id", item.ItemID, "cause", "operator_edit")
		}
		if item.Send != nil {
			send := *item.Send
			send.Input = cmd.Content
			item.Send = &send
		}
	}
	item.State, item.Revision = state, item.Revision+1
	original, durable := r.item, r.durable
	started := time.Now()
	if err := inboxMutationIO(f, r, func() error {
		if err := s.persistInboxMutation(ctx, original, item, durable, r.replay, remove); err != nil {
			return err
		}
		if remove && original.State == seam.InboxStateFailed {
			s.foldRefusalNotice(ctx, item)
		}
		return nil
	}); err != nil {
		s.log.Warn("conversation.inbox.mutation_refused", "module", "conversation", "conversation_id", item.ConversationID,
			"item_id", item.ItemID, "remove", remove, "cause", err.Error())
		return original, err
	}
	if f.inbox[item.ItemID] != r || !sameJSON(r.item, original) {
		return original, inboxClaimBatchChanged()
	}
	r.item = item
	notifyStateContext(ctx, seam.StateTopicConversationInbox, string(item.ConversationID), 0)
	s.finishInboxControl(item, nil)
	s.log.Info("conversation.inbox.changed", "module", "conversation", "conversation_id", item.ConversationID, "item_id", item.ItemID, "state", item.State, "revision", item.Revision, "append_ms", time.Since(started).Milliseconds())
	return item, nil
}

// The message is not in this conversation's queue: the host holds no queued
// copy of it, so there is nothing left for the person to take back. The
// closed refusal vocabulary names that outcome, so the page can tell it from a
// fault and the bridge records it as a receipt instead of a warning.
func inboxNotQueued() error {
	return seam.TypedError{Code: seam.CodeProtocolUnqualified, Phase: seam.PhaseValidation,
		Retryability: seam.RetryNever, Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
		Presentation: seam.PresentationUserAction, Message: "This message is no longer queued.",
		CauseType:       seam.RefusalTargetNotFound,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/conversation", Type: "inbox_missing"}}
}

// The exact record owns the mutation while the storage calls run. Keep its
// previous item visible to readers until the result can be published.
func inboxMutationIO(f *flightMemory, r *inboxRecord, write func() error) error {
	r.mutating = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		r.mutating = false
		announceQuietChange()
	}()
	return write()
}

func (s *Store) persistInboxMutation(ctx context.Context, original, item seam.InboxItem, durable bool, replay *inboxReplay, remove bool) error {
	if err := s.supersedeGoalWake(ctx, original); err != nil {
		return err
	}
	if err := s.supersedeJobWake(ctx, original, replay); err != nil {
		return err
	}
	if !durable {
		return nil
	}
	// The person who made the change hears about a write that failed. An edit
	// does not reopen an item that settled meanwhile (a stopped wake): the
	// changed record below answers it as a conflict.
	q, err := s.inboxQueue()
	if err != nil {
		return err
	}
	if remove {
		_, err = q.settled(item.ItemID, "removed")
	} else {
		_, err = q.requeued(replayQueueLine(item, replay))
	}
	return err
}
