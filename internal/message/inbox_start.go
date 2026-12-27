package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Authority) startInboxTurn(coord seam.AttachmentCoordinate) {
	store := a.store.(seam.InboxStore)
	// The start lasts as long as its steps do; only the authority stopping ends it.
	ctx, cancel := a.untilStopped()
	defer cancel()
	resolved, pending, resolveErr := a.resolveContextInbox(ctx, coord)
	if resolveErr != nil || pending {
		if resolveErr != nil {
			a.log.Warn("message: context inbox resolution failed", "effect", "queued inbox items are not started", "module", "message", "conversation_id", coord.ConversationID, "cause", resolveErr)
		}
		return
	}
	coord = resolved
	// Input for a Jobs worker whose task goes on belongs to the task's next
	// turn, which the work executor starts; a turn from here would run outside
	// the task.
	if owner, ok := a.store.(interface {
		TaskTurnOwnsInbox(context.Context, seam.OpaqueID) bool
	}); ok && owner.TaskTurnOwnsInbox(ctx, coord.ConversationID) {
		a.log.Info("message: inbox left to the Jobs task's next turn", "module", "message", "conversation_id", coord.ConversationID,
			"effect", "the queued items are that turn's input, in place of the host's message")
		return
	}
	if tasks, ok := a.store.(interface {
		RefuseLateTaskSteers(context.Context, seam.OpaqueID)
	}); ok {
		tasks.RefuseLateTaskSteers(ctx, coord.ConversationID)
	}
	// Input that waited on a running turn is delivered now; an idle wake made
	// only of child results first settles (inbox_child_results.go).
	boundary, settled := "idle_wake", false
	if a.takeInboxTurnWaited(coord.ConversationID) {
		boundary, settled = "turn_end", true
	}
	for ctx.Err() == nil {
		items, err := store.PrepareInboxStart(ctx, coord.ConversationID)
		items = seam.OutsideTasks(items)
		if err != nil || len(items) == 0 {
			if err != nil {
				a.log.Error("message: inbox read failed", "module", "message", "conversation_id", coord.ConversationID, "cause", typedCauseType(err))
			}
			return
		}
		tasks, ok := a.store.(interface {
			TaskStopped(context.Context, seam.OpaqueID) bool
		})
		stopped := ok && tasks.TaskStopped(ctx, coord.ConversationID)
		if inboxStartsNoTurn(items, stopped) {
			return
		}
		if !settled && allChildResults(items) {
			settled = true
			a.settleChildResults(ctx, store, coord.ConversationID, len(items))
			continue
		}
		// A goal that holds this child conversation's automatic work lets only the person's input start.
		var scope seam.InboxScope
		if items, scope = a.goalChildInboxScope(ctx, coord, items); len(items) == 0 || inboxStartsNoTurn(items, stopped) {
			return
		}
		ids := inboxIDs(items)
		if items[0].Send == nil {
			failure := seam.TypedError{Code: seam.CodeRouteUnavailable, Message: "The saved input has no dispatch context.", UnderlyingCause: seam.UnderlyingCause{Source: "message.inbox", Type: "inbox_send_context_missing"}}
			a.finishInboxStartFailure(store, coord, ids, "", failure)
			return
		}
		cmd := *items[0].Send
		cmd.ConversationID = coord.ConversationID
		cmd.CommandID, cmd.MessageID = seam.NewOpaqueID(), seam.NewOpaqueID()
		cmd.InboxItems = ids
		cmd.InboxBatch = items
		cmd.InboxScope = scope
		cmd.Input = seam.InboxContent(items)
		cmd.Origin = &seam.AcceptedOrigin{Kind: "local-gui", AttachmentCoordinate: coord}
		cmd.Origin.Transport = inboxTransport(items)
		operator := inboxBatchHasOperator(items)
		cmd.Origin.InboxOperator = &operator
		choice := seam.ConversationModelChoice{Source: "none"}
		// The route is resolved again at delivery, so only that host read may
		// qualify a later preference write for an accumulated inbox turn.
		cmd.ModelChoiceRevision = nil
		if choices, ok := a.store.(seam.ConversationModelChoiceStore); ok {
			currentChoice, choiceErr := choices.ReadConversationModelChoice(ctx, coord.Endpoint, coord.ConversationID, nil)
			if choiceErr != nil {
				a.finishInboxStartFailure(store, coord, ids, "", choiceErr)
				return
			}
			choice = currentChoice
			revision := currentChoice.Revision
			cmd.ModelChoiceRevision = &revision
		}
		selectionSource, derivedSource, preserved := selectInboxModelChoice(&cmd, choice)
		a.logInboxModelSelection(cmd, coord, selectionSource, derivedSource, preserved)
		// The batch is handed to this turn once: the turn's admission claims
		// it, and a turn that does not start returns it to the composer.
		sink := inboxOperationSink{}
		accepted, sendErr := a.Send(ctx, cmd, sink)
		if accepted.State == seam.AcceptanceAccepted && accepted.OperationID != "" {
			if sendErr != nil {
				a.log.Warn("message: accepted inbox delivery notification failed", "module", "message", "conversation_id", coord.ConversationID,
					"command_id", cmd.CommandID, "operation_id", accepted.OperationID, "cause_type", typedCauseType(sendErr),
					"effect", "the accepted operation retains the original batch")
			} else {
				a.log.Info("message: inbox next turn started", "module", "message", "conversation_id", coord.ConversationID, "operation_id", accepted.OperationID, "item_count", len(ids), "item_ids", ids, "model_delivery", false)
			}
			a.logChildResultDelivery(coord.ConversationID, accepted.OperationID, boundary, items)
			return
		}
		if sendErr != nil {
			if inboxBatchChanged(sendErr) {
				a.log.Debug("message: inbox batch refreshed", "module", "message", "conversation_id", coord.ConversationID, "item_count", len(ids), "cause", typedCauseType(sendErr))
				continue
			}
			a.finishInboxStartFailure(store, coord, ids, "", sendErr)
			return
		}
		if accepted.State != seam.AcceptanceAccepted || accepted.OperationID == "" {
			failure := errors.New("inbox turn was not accepted")
			if accepted.Error != nil {
				failure = *accepted.Error
			}
			if inboxBatchChanged(failure) {
				a.log.Debug("message: inbox batch refreshed", "module", "message", "conversation_id", coord.ConversationID, "item_count", len(ids), "cause", typedCauseType(failure))
				continue
			}
			a.finishInboxStartFailure(store, coord, ids, "", failure)
			return
		}
	}

}

func inboxBatchHasOperator(items []seam.InboxItem) bool {
	operatorFound := false
	for _, item := range items {
		if item.IsHostImageNote() {
			continue
		}
		if item.Origin != seam.InboxOriginOperator {
			return false
		}
		operatorFound = true
	}
	return operatorFound
}

// inboxStartsNoTurn: only the host's image notes and input whose request was
// refused wait; both go along with the next request made for another reason.
// In the chat of a stopped Jobs task everything but the person's input does.
func inboxStartsNoTurn(items []seam.InboxItem, stopped bool) bool {
	if len(items) == 0 {
		return false
	}
	for _, item := range items {
		if !item.IsHostImageNote() && !item.WaitsForRequest() && (!stopped || item.Origin == seam.InboxOriginOperator) {
			return false
		}
	}
	return true
}

func selectInboxModelChoice(cmd *seam.SendCommand, choice seam.ConversationModelChoice) (source, derivedSource string, preserved bool) {
	if choice.Source == "saved" && choice.RouteModel != nil {
		cmd.RouteModel = choice.RouteModel
		cmd.ExecutionMode = choice.RouteModel.ExecutionMode
		cmd.ModelBindingID = ""
		cmd.ExpectedBinding = nil
		cmd.ExpectedCredentialReference = ""
		return "saved", "", true
	}
	if cmd.RouteModel != nil {
		cmd.ExecutionMode = cmd.RouteModel.ExecutionMode
		cmd.ModelBindingID = ""
		cmd.ExpectedBinding = nil
		return "pending_route", "", true
	}
	if cmd.ModelBindingID != "" || cmd.ExpectedBinding != nil {
		return "pending_binding", "", true
	}
	if choice.RouteModel != nil {
		cmd.RouteModel = choice.RouteModel
		cmd.ExecutionMode = choice.RouteModel.ExecutionMode
		return "defaultsource", string(choice.Source), false
	}
	return "defaultsource", string(choice.Source), false
}

func (a *Authority) logInboxModelSelection(cmd seam.SendCommand, coord seam.AttachmentCoordinate, source, derivedSource string, preserved bool) {
	attrs := []any{"module", "message", "conversation_id", coord.ConversationID, "command_id", cmd.CommandID,
		"config_revision", cmd.ConfigRevision.String(), "selection_source", source, "selection_preserved", preserved}
	if derivedSource != "" {
		attrs = append(attrs, "derived_source", derivedSource)
	}
	if choice := cmd.RouteModel; choice != nil {
		attrs = append(attrs, "account_id", choice.AccountID, "route_instance_id", choice.RouteInstanceID,
			"route_type_id", choice.RouteTypeID, "billing_lane_id", choice.BillingLaneID,
			"vendor_model_id", choice.VendorModelID, "execution_mode", choice.ExecutionMode)
	} else if binding := cmd.ExpectedBinding; binding != nil {
		attrs = append(attrs, "model_binding_id", binding.ModelBindingID, "account_id", binding.AccountID,
			"route_instance_id", binding.RouteInstanceID, "route_type_id", binding.RouteTypeID,
			"billing_lane_id", binding.BillingLaneID, "vendor_model_id", binding.VendorModelID,
			"execution_mode", binding.ExecutionMode)
	} else if cmd.ModelBindingID != "" {
		attrs = append(attrs, "model_binding_id", cmd.ModelBindingID)
	}
	a.log.Info("message: inbox model selection resolved", attrs...)
}

func inboxTransport(items []seam.InboxItem) string {
	if len(items) == 0 {
		return ""
	}
	transport := items[0].Transport
	for _, item := range items[1:] {
		if item.Transport != transport {
			return "mixed"
		}
	}
	return transport
}

func (a *Authority) finishInboxStartFailure(store seam.InboxStore, coord seam.AttachmentCoordinate, ids []seam.OpaqueID, op seam.OpaqueID, err error) {
	// Another real owner or a changed unclaimed batch is not failed input.
	// The active owner's terminal hint and normal activation discover it again.
	var typed seam.TypedError
	if errors.As(err, &typed) && typed.Code == seam.CodeConversationBusy {
		if typed.UnderlyingCause.Type == "inbox_claim_write_failed" {
			// An idle conversation has no active turn to trigger another boundary.
			time.AfterFunc(time.Second, func() { a.scheduleInbox(coord.ConversationID) })
		}
		return
	}
	if inboxBatchChanged(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	state, cause := seam.InboxStateFailed, typedCauseType(err)

	if finishErr := store.FinishInbox(context.Background(), ids, op, state, cause); finishErr != nil {
		a.log.Error("message: inbox start retention failed", "module", "message", "cause", typedCauseType(finishErr))
	}
	a.noticeInboxRefusal(coord, ids, err)
}

// JournalSink owns the actual stream and results. The frontend learns this new
// operation through durable frames, so a reload cannot lose a pending send.
type inboxOperationSink struct{}

func (inboxOperationSink) Accepted(seam.Accepted) error { return nil }
func (inboxOperationSink) Emit(seam.StreamEvent) error  { return nil }
func (inboxOperationSink) Result(seam.Result) error     { return nil }
func (inboxOperationSink) Error(seam.ErrorEvent) error  { return nil }

// A writer detected an arrival/edit between the host snapshot and atomic
// admission. Re-read in this same pump; no refusal, cap, or user retry wall.
func inboxBatchChanged(err error) bool {
	var typed seam.TypedError
	return errors.As(err, &typed) && (typed.UnderlyingCause.Type == "inbox_input_changed" || typed.UnderlyingCause.Type == "inbox_batch_changed")
}
