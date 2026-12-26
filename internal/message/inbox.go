package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Authority) SubmitInbox(ctx context.Context, cmd seam.InboxSubmit) (seam.InboxItem, error) {
	arrivedAt := time.Now()
	store, ok := a.store.(seam.InboxStore)
	if !ok {
		return seam.InboxItem{}, errors.New("conversation inbox is unavailable")
	}
	if hasProviderParts(cmd.Content, 0) {
		return seam.InboxItem{}, errors.New("provider continuation state is not operator input")
	}
	if !cmd.ExactTarget {
		resolved, _, err := a.resolveContextInbox(ctx, cmd.AttachmentCoordinate)
		if err != nil {
			return seam.InboxItem{}, err
		}
		cmd.AttachmentCoordinate = resolved
	}
	if cmd.RouteModel == nil {
		a.mu.Lock()
		for _, op := range a.inFlight {
			if op.conversationID == cmd.ConversationID {
				binding := op.binding
				cmd.FallbackBinding = &binding
				if op.routeModel != nil {
					choice := op.routeModel.RouteModelIntent
					if cmd.ExactTarget {
						cmd.FallbackRouteModel = &choice
					} else {
						cmd.RouteModel = &choice
					}
				}
				break
			}
		}
		a.mu.Unlock()
	}
	// Send now: the running turn is cancelled once the message's line is saved
	// in the inbox queue log (OnQueued runs after that append), or, on the
	// non-exact route, when interruptCancelGrace runs out first (interruptCancel).
	var interrupt *interruptCancel
	if cmd.Mode == "interrupt" {
		cmd.InterruptOperationID = a.conversationOperation(cmd.ConversationID, "")
		a.log.Info("message: send now arrived", "module", "message", "conversation_id", cmd.ConversationID, "item_id", cmd.ItemID,
			"target_operation_id", cmd.InterruptOperationID, "resolve_ms", time.Since(arrivedAt).Milliseconds())
		if cmd.InterruptOperationID != "" {
			if cmd.ExactTarget {
				// Only a newly admitted item may cancel. A refusal or replay
				// must never cancel a turn that started since the first press.
				cmd.OnQueued = func() {
					interrupt = a.newInterruptCancel(ctx, "send_now", cmd.ConversationID, cmd.ItemID, cmd.InterruptOperationID, arrivedAt)
					interrupt.fire("queue_line_saved")
				}
			} else {
				interrupt = a.newInterruptCancel(ctx, "send_now", cmd.ConversationID, cmd.ItemID, cmd.InterruptOperationID, arrivedAt)
				defer interrupt.release()
				cmd.OnQueued = func() { interrupt.fire("queue_line_saved") }
			}
		}
	}
	item, err := store.SubmitInbox(ctx, cmd)
	seen := map[seam.OpaqueID]bool{cmd.ConversationID: true}
	for !cmd.ExactTarget && errors.Is(err, seam.ErrInboxSuccessorChanged) {
		resolved, _, resolveErr := a.resolveContextInbox(ctx, cmd.AttachmentCoordinate)
		if resolveErr != nil {
			return seam.InboxItem{}, resolveErr
		}
		if seen[resolved.ConversationID] || len(seen) >= 128 {
			return seam.InboxItem{}, err
		}
		seen[resolved.ConversationID] = true
		cmd.AttachmentCoordinate = resolved
		item, err = store.SubmitInbox(ctx, cmd)
	}
	if interrupt != nil {
		saved := time.Since(arrivedAt).Milliseconds()
		if err != nil {
			a.log.Warn("message: send now not saved", "module", "message", "conversation_id", cmd.ConversationID, "item_id", cmd.ItemID,
				"target_operation_id", cmd.InterruptOperationID, "arrived_to_saved_ms", saved, "cause", err.Error(),
				"effect", "the turn was cancelled if the message was queued; the page keeps the text as a held message")
		} else {
			a.log.Info("message: send now saved", "module", "message", "conversation_id", cmd.ConversationID, "item_id", item.ItemID,
				"target_operation_id", cmd.InterruptOperationID, "arrived_to_saved_ms", saved)
		}
	}
	if err != nil {
		return item, err
	}
	a.rememberInboxOwner(cmd.AttachmentCoordinate)
	if !cmd.ExactTarget && item.InterruptOperationID != "" && interrupt != nil {
		// A replayed submission was queued by an earlier call and never reached
		// OnQueued here; this is a no-op when the cancel was already issued.
		interrupt.fire("after_saved")
	}
	if cmd.HostAuthored {
		return item, err
	}
	operation := a.conversationOperation(cmd.ConversationID, "")
	delivered := a.steerSubmittedInbox(ctx, item)
	if cmd.Mode != "interrupt" && operation != "" && (delivered || a.InputWaits(operation)) {
		// The person's message is read now, not when the running command ends.
		actor := seam.LiveControlActor{PrincipalID: cmd.Endpoint.PrincipalID, Endpoint: &cmd.Endpoint}
		a.moveCommands(ctx, actor, operation, a.waitingCommands(ctx, actor, operation))
	}
	if delivered {
		item.State = seam.InboxStateDelivered
		return item, nil
	}
	a.scheduleInbox(cmd.ConversationID)
	return item, err
}

func (a *Authority) rememberInboxOwner(coord seam.AttachmentCoordinate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inboxOwners == nil {
		a.inboxOwners = map[seam.OpaqueID]seam.AttachmentCoordinate{}
	}
	a.inboxOwners[coord.ConversationID] = coord
}

// StopConversation keeps plain Stop distinct from Send-now. Both cancel the
// running operation (when asked names one, only that one); only
// intent=interrupt also stamps the pending batch with that operation as its
// target (so a goal sees a replace, not a stop), and that capture never decides
// whether the cancel happens.
//
// It also reports what it decided about: the operation it found running in the
// conversation (empty when nothing ran or the asked one no longer does, which
// is the not_found answer) and the intent it applied. The bridge logs that with
// its lane and queue wait on every stop press.
func (a *Authority) StopConversation(ctx context.Context, coord seam.AttachmentCoordinate, intent seam.InboxStopIntent, asked seam.OpaqueID) (seam.CancelOutcome, seam.OpaqueID, seam.InboxStopIntent, error) {
	id := coord.ConversationID
	target := a.conversationOperation(id, asked)
	if intent == "" {
		intent = seam.InboxStopIntentStop
	}
	if target == "" {
		return seam.CancelNotFound, "", intent, nil
	}
	outcome, err := a.stopTarget(ctx, coord, target, intent)
	return outcome, target, intent, err
}

func (a *Authority) stopTarget(ctx context.Context, coord seam.AttachmentCoordinate, target seam.OpaqueID, intent seam.InboxStopIntent) (seam.CancelOutcome, error) {
	id := coord.ConversationID
	if intent == seam.InboxStopIntentStop {
		return a.Cancel(ctx, target)
	}
	if intent != seam.InboxStopIntentInterrupt {
		return seam.CancelNotFound, errors.New("unsupported conversation stop intent")
	}
	// The cancel never depends on the capture: it is issued as soon as the
	// capture is done, or after interruptCancelGrace, whichever is first, and
	// whatever the capture found.
	cancel := a.newInterruptCancel(ctx, "stop_interrupt", id, "", target, time.Now())
	defer cancel.release()
	store, ok := a.store.(seam.InboxInterruptStore)
	if !ok {
		a.log.Error("message: inbox interrupt intent capture failed", "module", "message", "conversation_id", id, "operation_id", target,
			"cause", "durable inbox interrupt intent is unavailable", "effect", "the turn is cancelled; a goal may read it as a plain stop")
		return cancel.fire("no_capture_store")
	}
	capture, captureErr := store.CapturePendingInboxInterrupt(ctx, coord, target)
	if captureErr != nil {
		a.log.Error("message: inbox interrupt intent capture failed", "module", "message",
			"conversation_id", id, "target_operation_id", target, "cause", captureErr.Error(),
			"effect", "the turn is cancelled anyway; a goal may read it as a plain stop")
	} else {
		a.log.Info("message: inbox interrupt intent captured", "module", "message",
			"conversation_id", id, "target_operation_id", target,
			"matched_item_count", len(capture.MatchedItemIDs), "pending_item_count", len(capture.PendingItemIDs),
			"skipped_prior_intent", capture.SkippedPriorIntent)
	}
	return cancel.fire("after_capture")
}

func inboxIDs(items []seam.InboxItem) []seam.OpaqueID {
	ids := make([]seam.OpaqueID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ItemID)
	}
	return ids
}

// Capture before inbox admission: a terminal callback may start the replacement
// as soon as its item commits. Interruption must never cancel that successor.
// With asked set, only that operation counts.
func (a *Authority) conversationOperation(id, asked seam.OpaqueID) seam.OpaqueID {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, op := range a.inFlight {
		if op.conversationID == id && (asked == "" || op.operationID == asked) {
			return op.operationID
		}
	}
	return ""
}
