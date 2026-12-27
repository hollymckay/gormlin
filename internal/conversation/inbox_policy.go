package conversation

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// pendingInbox lists the pending batch of one conversation. The goal source
// policy runs outside the state lock because it may call back into the store.
func (s *Store) pendingInbox(ctx context.Context, conversationID seam.OpaqueID) ([]seam.InboxItem, bool, error) {
	items, changed, _, err := s.qualifyPendingInbox(ctx, conversationID)
	return items, changed, err
}

// qualifyPendingInbox also returns held: goal wakes the policy withdraws whose
// withdrawal could not be written. They stay pending and out of this batch, the
// batch does not count as changed, and the next gather tries again.
func (s *Store) qualifyPendingInbox(ctx context.Context, conversationID seam.OpaqueID) ([]seam.InboxItem, bool, map[seam.OpaqueID]bool, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if err := s.followMain(ctx, conversationID); err != nil {
		return nil, false, nil, err
	}
	f := s.flight()
	for {
		changed := quietChanged()
		f.mu.Lock()
		if !f.inboxWritingLocked(conversationID) {
			break
		}
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, false, nil, ctx.Err()
		}
	}
	// A claim that failed is undone here; one in progress hides its items
	// (pendingOrdered). Neither makes this read fail.
	s.releaseStuckInboxClaimsLocked(ctx, f, conversationID)
	if err := f.checkInboxRehome(conversationID); err != nil {
		f.mu.Unlock()
		return nil, false, nil, err
	}
	items := itemsOf(f.pendingOrdered(conversationID))
	f.mu.Unlock()
	retained := make([]seam.InboxItem, 0, len(items))
	changed := false
	var held map[seam.OpaqueID]bool
	for _, item := range items {
		if s.inboxSourcePolicy == nil || item.Origin != "goal" || item.EditedBy != "" {
			s.withdrawalSettled(item, "no_longer_withdrawn")
			retained = append(retained, item)
			continue
		}
		cause, policyErr := s.inboxSourcePolicy(ctx, item)
		if policyErr != nil {
			return nil, changed, nil, policyErr
		}
		if cause == "" {
			s.withdrawalSettled(item, "no_longer_withdrawn")
			retained = append(retained, item)
			continue
		}
		if len(cause) > 128 {
			return nil, changed, nil, fmt.Errorf("conversation: inbox source policy cause exceeds its bound")
		}
		// The item is left out of this batch. A withdrawal that could not be
		// written holds the wake pending without changing the batch, so no
		// caller gathers again at once; an item cancelled, or edited or taken
		// meanwhile, changes the batch and is decided again at the next gather.
		// A caller whose context ended (waiting on the placement lease or the
		// write) stops the gather: nothing more is prepared under it. A lease
		// or write error that is not the cancellation itself is returned with
		// it, so its cause is not lost.
		cancelled, writeErr := s.cancelPendingInbox(ctx, item, cause)
		if writeErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				if !contextEnded(writeErr) {
					ctxErr = errors.Join(ctxErr, writeErr)
				}
				return nil, changed, nil, ctxErr
			}
			if held == nil {
				held = map[seam.OpaqueID]bool{}
			}
			held[item.ItemID] = true
			continue
		}
		if cancelled {
			s.withdrawalSettled(item, "withdrawn")
		} else {
			s.withdrawalSettled(item, "item_changed")
			s.log.Info("conversation.inbox.goal_policy_deferred", "module", "conversation", "conversation_id", item.ConversationID,
				"item_id", item.ItemID, "policy_cause", cause, "effect", "left out of this batch; the next gather decides it again")
		}
		changed = true
	}
	return retained, changed, held, nil
}

// withoutHeld drops the goal wakes a gather held back from a pending list.
func withoutHeld(items []seam.InboxItem, held map[seam.OpaqueID]bool) []seam.InboxItem {
	if len(held) == 0 {
		return items
	}
	out := make([]seam.InboxItem, 0, len(items))
	for _, item := range items {
		if !held[item.ItemID] {
			out = append(out, item)
		}
	}
	return out
}

// cancelPendingInbox withdraws one pending goal wake. cancelled is false with
// no error when the item changed meanwhile; the error is a lease or write
// failure, after which the wake stays pending and is tried at the next gather.
func (s *Store) cancelPendingInbox(ctx context.Context, item seam.InboxItem, cause string) (bool, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	// Archive and rollover share this conversation's placement lease.
	lease, err := s.homes.ConversationLifecycle().Acquire(ctx, string(item.ConversationID))
	if err != nil {
		s.withdrawalFailed(item, "lease", err)
		return false, err
	}
	defer lease.Release()
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.inbox[item.ItemID]
	if !ok || r.mutating || r.rehome != nil || r.claim != nil || r.item.State != "pending" || r.item.Origin != "goal" || r.item.EditedBy != "" || !sameJSON(r.item, item) {
		return false, nil
	}
	if err := inboxMutationIO(f, r, func() error { return s.supersedeGoalWake(ctx, item) }); err != nil {
		s.withdrawalFailed(item, "write", err)
		return false, err
	}
	if f.inbox[item.ItemID] != r || !sameJSON(r.item, item) {
		return false, nil
	}
	r.item.State, r.item.Cause, r.item.Revision = "cancelled", cause, r.item.Revision+1
	notifyStateContext(ctx, seam.StateTopicConversationInbox, string(r.item.ConversationID), 0)
	s.finishInboxControl(r.item, nil)
	s.log.Info("conversation.inbox.goal_policy_decision", "module", "conversation", "conversation_id", r.item.ConversationID,
		"item_id", item.ItemID, "state", r.item.State, "cause", cause, "revision", r.item.Revision)
	return true, nil
}
