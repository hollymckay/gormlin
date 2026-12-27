package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// prepareInboxItemsLocked moves pending items to preparing; f.mu is held.
func (f *flightMemory) prepareInboxItemsLocked(ctx context.Context, items []seam.InboxItem, operationID seam.OpaqueID, boundary seam.InboxBoundary, sequence uint64) {
	for _, item := range items {
		r := f.inbox[item.ItemID]
		if r == nil || r.item.State != "pending" {
			continue
		}
		r.item.State, r.item.OperationID, r.item.Boundary, r.item.Sequence = "preparing", operationID, boundary, sequence
		r.item.Revision++
		notifyStateContext(ctx, seam.StateTopicConversationInbox, string(r.item.ConversationID), 0)
	}
}

// PrepareInboxTurn takes everything pending in the conversation at a tool
// boundary, as one batch, and retains its exact working turn. No observed inventory or generation from a submitter
// participates in this host-owned delivery.
func (s *Store) PrepareInboxTurn(ctx context.Context, target seam.LiveControlTarget, revision uint64) (batch seam.InboxBatch, err error) {
	return s.PrepareInboxTurnScoped(ctx, target, revision, seam.InboxScopeAll)
}

// PrepareInboxTurnScoped is PrepareInboxTurn drawing the batch from only the
// pending items scope takes; the rest stay pending and unclaimed.
func (s *Store) PrepareInboxTurnScoped(ctx context.Context, target seam.LiveControlTarget, revision uint64, scope seam.InboxScope) (batch seam.InboxBatch, err error) {
	s.awaitInboxRestore(ctx)
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	// Source policy runs unlocked. Requalify its exact snapshot before owning
	// the batch; if it raced an edit, gather again instead of failing the turn.
	f := s.flight()
	_, origin, _ := readAcceptedDispatch(ctx, target.OperationID)
	task := taskOriginOf(origin)
	var items []seam.InboxItem
	var held map[seam.OpaqueID]bool
	for {
		if err = ctx.Err(); err != nil {
			return batch, err
		}
		items, _, held, err = s.qualifyPendingInbox(ctx, target.Conversation.ConversationID)
		f.mu.Lock()
		items = scope.InScope(f.withoutNextTurnSteers(items, target.OperationID, task))
		f.mu.Unlock()
		if err != nil || len(items) == 0 {
			return batch, err
		}
		f.mu.Lock()
		if f.rolloverFences[target.Conversation.ConversationID] != "" {
			f.mu.Unlock()
			return batch, inboxRolloverHold()
		}
		if err = f.checkInboxRehome(target.Conversation.ConversationID); err != nil {
			f.mu.Unlock()
			return batch, err
		}
		// A goal wake whose withdrawal failed stays pending; it is not a change
		// to gather again for, and its withdrawal is retried at the next boundary.
		current := withoutHeld(itemsOf(f.pendingOrdered(target.Conversation.ConversationID)), held)
		if sameJSON(scope.InScope(f.withoutNextTurnSteers(current, target.OperationID, task)), items) {
			break
		}
		f.mu.Unlock()
	}
	defer f.mu.Unlock()
	turn := seam.WorkingTurn{Sequence: revision + 1, Role: seam.WorkingTurnUser, SourceUsageAttemptID: target.UsageAttemptID}
	if digest, ok := seam.ChildResultDigest(items); ok {
		// The same digest seam.InboxContent opens a next-turn batch with.
		turn.Content.Blocks = append(turn.Content.Blocks, digest)
	}
	for _, item := range items {
		expanded := seam.InboxPart([]seam.InboxItem{item}, len(items) > 1, len(turn.Content.Blocks) > 0)
		start := len(turn.Content.Blocks) + len(expanded.Blocks) - len(item.Content.Blocks)
		turn.Content.Blocks = append(turn.Content.Blocks, expanded.Blocks...)
		turn.ControlLinks = append(turn.ControlLinks, seam.WorkingTurnControlLink{InboxItemID: item.ItemID, InboxEditedBy: item.EditedBy, InboxProvenance: item.Provenance, Boundary: "tool_round", InboxOrigin: item.Origin, InboxSourceRef: item.SourceRef, InboxChildResult: item.ChildResult, InboxTransport: item.Transport, InboxBlockStart: start, InboxBlockCount: len(item.Content.Blocks)})
	}
	claim, err := s.beginInboxClaimLocked(ctx, f, items, target.OperationID, "tool_round", turn.Sequence)
	if err != nil {
		return batch, err
	}
	if err = insertWorkingTurn(ctx, target.OperationID, turn); err != nil {
		s.abortInboxClaimLocked(context.WithoutCancel(ctx), f, claim, "working_turn_insert_failed")
		return batch, err
	}
	// Insertion is in-memory and atomic. Keeping the inbox lock through it
	// leaves the batch pending on failure, with no partial claim to unwind.
	f.prepareInboxItemsLocked(ctx, items, target.OperationID, "tool_round", turn.Sequence)
	s.finishInboxClaimLocked(ctx, f, claim)
	for i := range items {
		items[i] = f.inbox[items[i].ItemID].item
	}
	s.log.Info("conversation.inbox.prepared", "module", "conversation", "conversation_id", target.Conversation.ConversationID, "operation_id", target.OperationID, "boundary", "tool_round", "item_count", len(items), "sequence", turn.Sequence, "inbox_scope", inboxScopeName(scope), "model_delivery", false)
	return seam.InboxBatch{Items: items, Turn: &turn, Revision: turn.Sequence}, nil
}

func (s *Store) PrepareInboxStart(ctx context.Context, conversationID seam.OpaqueID) ([]seam.InboxItem, error) {
	s.awaitInboxRestore(ctx)
	items, _, err := s.pendingInbox(ctx, conversationID)
	return items, err
}

func (s *Store) FinishInbox(ctx context.Context, ids []seam.OpaqueID, operationID seam.OpaqueID, state seam.InboxState, cause string) error {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	if len(ids) == 0 {
		return nil
	}
	f := s.flight()
	for _, id := range ids {
		finished, appended, err := s.finishOneInbox(ctx, f, id, operationID, state, cause)
		if err != nil {
			return err
		}
		if !finished {
			continue
		}
		// Written after the delivery: a crash in between offers it again
		// (docs/manual/chat.md).
		s.queueInboxOutcome(f, appended, state, cause)
		if appended.AgentMessage != nil {
			s.logAgentMainDelivery(appended, len(ids))
		}
		if appended.DAGHold != nil {
			s.logDAGHoldDelivery(appended, len(ids))
		}
		if operationID != "" {
			raw, marshalErr := json.Marshal(seam.InboxChangedEvent{Item: appended})
			if marshalErr != nil {
				return marshalErr
			}
			// The frame shares the owning operation and is replayed by the
			// normal journal. Item identity, not text, identifies the inline input.
			eventKey := "inbox:" + string(id) + ":" + string(state)
			if state == seam.InboxStatePending {
				eventKey += ":" + strconv.FormatInt(appended.Revision, 10)
			}
			if _, err = appendCanonicalFrame(ctx, seam.ConversationFrame{FrameCoordinate: seam.FrameCoordinate{FrameID: seam.NewOpaqueID(), ConversationID: appended.ConversationID},
				OperationID: operationID, SchemaVersion: seam.InboxChangedSchema, EventKey: eventKey,
				Payload: raw, CreatedAt: time.Now().UTC()}, nil); err != nil {
				return err
			}
		}
		s.log.Info("conversation.inbox.delivery", "module", "conversation", "item_id", id, "operation_id", operationID, "state", state, "cause", cause)
	}
	return nil
}

func (s *Store) finishOneInbox(ctx context.Context, f *flightMemory, id, operationID seam.OpaqueID, state seam.InboxState, cause string) (bool, seam.InboxItem, error) {
	ctx, flushNotifications := stateNotificationScope(ctx)
	defer flushNotifications()
	var r *inboxRecord
	var dispatchedAt *time.Time
	for {
		f.mu.Lock()
		r = f.inbox[id]
		if !ownsInboxDelivery(r, operationID) {
			f.mu.Unlock()
			return false, seam.InboxItem{}, nil
		}
		if r.rehome != nil {
			status := inboxRehomeStatus(r.rehome)
			f.mu.Unlock()
			return false, seam.InboxItem{}, status
		}
		if holdErr := s.inboxClaimHoldLocked(ctx, f, r); holdErr != nil {
			f.mu.Unlock()
			return false, seam.InboxItem{}, holdErr
		}
		control := f.live[id]
		if !controlNeedsUsageTime(r, control, state) {
			break
		}
		snapshot, snapshotErr := controlUsageSnapshot(r, control)
		attempt := r.attempt
		f.mu.Unlock()
		if snapshotErr != nil {
			return false, seam.InboxItem{}, snapshotErr
		}
		// This host-owned usage source can reenter inbox and control methods.
		// As before, missing usage is a timestamp fallback, not a refusal.
		_, view, usageErr := readTargetUsage(context.WithoutCancel(ctx), attempt, operationID)
		f.mu.Lock()
		current, currentControl := f.inbox[id], f.live[id]
		if current != r || currentControl != control {
			f.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return false, seam.InboxItem{}, err
			}
			continue
		}
		if current.rehome != nil {
			status := inboxRehomeStatus(current.rehome)
			f.mu.Unlock()
			return false, seam.InboxItem{}, status
		}
		if holdErr := s.inboxClaimHoldLocked(ctx, f, current); holdErr != nil {
			f.mu.Unlock()
			return false, seam.InboxItem{}, holdErr
		}
		currentSnapshot, snapshotErr := controlUsageSnapshot(current, currentControl)
		if snapshotErr != nil {
			f.mu.Unlock()
			return false, seam.InboxItem{}, snapshotErr
		}
		if !bytes.Equal(snapshot, currentSnapshot) {
			f.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return false, seam.InboxItem{}, err
			}
			continue
		}
		if usageErr == nil && view.DispatchedAt != nil {
			at := *view.DispatchedAt
			dispatchedAt = &at
		}
		break
	}
	defer f.mu.Unlock()
	// Releasing a stuck claim can itself restore the row to pending.
	if !ownsInboxDelivery(r, operationID) {
		return false, seam.InboxItem{}, nil
	}
	item := r.item
	started := time.Now()
	if write := s.inboxDeliveryWrite(ctx, r, item, state, cause); write != nil {
		err := inboxMutationIO(f, r, write)
		if err != nil {
			if !seam.HasInboxDeliveryDiagnosticOwner(ctx) {
				s.log.Warn("conversation.inbox.delivery_write_failed", "module", "conversation", "conversation_id", item.ConversationID,
					"item_id", id, "operation_id", operationID, "delivery_attempt_id", r.attempt, "state", state,
					"delivery_cause", cause, "cause", err.Error(), "append_ms", time.Since(started).Milliseconds())
			}
			return false, seam.InboxItem{}, err
		}
	}
	if f.inbox[id] != r || r.item.Revision != item.Revision {
		err := inboxClaimBatchChanged()
		if !seam.HasInboxDeliveryDiagnosticOwner(ctx) {
			s.log.Warn("conversation.inbox.delivery_owner_changed", "module", "conversation", "conversation_id", item.ConversationID,
				"item_id", id, "operation_id", operationID, "revision", item.Revision, "cause", err.Error())
		}
		return false, seam.InboxItem{}, err
	}
	dropTurn := (state == "pending" || (state == "failed" && !inboxDeliveryUncertain(cause))) && item.State == "preparing" && item.Boundary == "tool_round"
	if dropTurn {
		// Roll back only the unconsumed input linked to this item. The working
		// turn store is in memory. Failed persistence leaves the owner intact.
		removeInboxWorkingTurn(operationID, item.Sequence, id)
	}
	r.item.State, r.item.OperationID, r.item.Cause, r.item.Revision = state, operationID, cause, item.Revision+1
	r.deliveryClaimID = ""
	if state == "pending" {
		r.item.OperationID, r.item.Boundary, r.item.Sequence, r.attempt = "", "", 0, ""
		r.returned = cause == seam.CauseInterruptedBySteer
	}
	notifyStateContext(ctx, seam.StateTopicConversationInbox, string(item.ConversationID), 0)
	s.finishInboxControl(r.item, dispatchedAt)
	s.log.Debug("conversation.inbox.delivery_published", "module", "conversation", "conversation_id", item.ConversationID,
		"item_id", id, "operation_id", operationID, "delivery_attempt_id", r.attempt, "state", state,
		"revision", r.item.Revision, "cause", cause, "append_ms", time.Since(started).Milliseconds())
	return true, r.item, nil
}

func ownsInboxDelivery(r *inboxRecord, operationID seam.OpaqueID) bool {
	return r != nil && ((r.item.State == "preparing" && r.item.OperationID == operationID) || (r.item.State == "pending" && operationID == ""))
}

// persistInboxDelivery runs with the exact row reserved and flight.mu free:
// a goal or job wake that will not be delivered is withdrawn from its owner's
// recovery. FinishInbox writes the inbox queue log line (queueInboxOutcome).
func (s *Store) persistInboxDelivery(ctx context.Context, item seam.InboxItem, replay *inboxReplay) error {
	if err := s.supersedeGoalWake(ctx, item); err != nil {
		return err
	}
	return s.supersedeJobWake(ctx, item, replay)
}
