package message

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Historical control events supplement earlier turns. The current turn's
// accepted goal and its control events travel independently.
func (a *Authority) replayGoalControlHistory(ctx context.Context, history seam.Transcript, cmd seam.SendCommand) map[seam.OpaqueID][]seam.GoalControlEvent {
	events, err := a.goalControlHistory(ctx, history, cmd)
	if err != nil {
		cause, _ := diag.RedactOperatorSummary(err.Error())
		a.logWith(cmd.OperationID, cmd.TraceID).Warn("message: goal control history unavailable", "receipt", true,
			"decision_point", "goal_control_history", "operation_id", cmd.OperationID, "conversation_id", cmd.ConversationID,
			"cause_type", typedCauseType(err), "cause", cause, "effect", "goal control events not replayed into this turn")
	}
	return events
}

func (a *Authority) mergeDeliveredToolRoundHistory(ctx context.Context, history seam.Transcript, cmd seam.SendCommand,
	operations []seam.OpaqueID, byOperation map[seam.OpaqueID][]seam.GoalControlEvent, reader seam.GoalControlEventAuthority) map[seam.OpaqueID][]seam.GoalControlEvent {
	if byOperation == nil {
		byOperation = make(map[seam.OpaqueID][]seam.GoalControlEvent, len(operations))
	}
	if a.store == nil || cmd.Origin == nil ||
		cmd.Origin.AttachmentCoordinate.ConversationID != cmd.ConversationID {
		return byOperation
	}
	inbox, ok := a.store.(seam.InboxStore)
	if !ok {
		return byOperation
	}
	items, err := inbox.ListInbox(ctx, cmd.Origin.AttachmentCoordinate)
	if err != nil {
		cause, _ := diag.RedactOperatorSummary(err.Error())
		a.logWith(cmd.OperationID, cmd.TraceID).Warn("message: goal control delivery history unavailable", "effect", "goal control delivery history is omitted from this turn's context",
			"receipt", true, "decision_point", "goal_control_history", "operation_id", cmd.OperationID, "conversation_id", cmd.ConversationID,
			"source", "conversation_inbox", "cause_type", typedCauseType(err), "cause", cause)
		return byOperation
	}
	wanted := make(map[seam.OpaqueID]bool, len(operations))
	for _, id := range operations {
		wanted[id] = true
	}
	byItem := make(map[seam.OpaqueID]seam.InboxItem)
	toolRoundIDs := make([]seam.OpaqueID, 0)
	for _, item := range items {
		if !wanted[item.OperationID] || item.ConversationID != cmd.ConversationID || item.Boundary != "tool_round" {
			continue
		}
		if item.State == "delivered" || (item.State == "failed" && item.Cause == "provider_handoff_unconfirmed") {
			byItem[item.ItemID] = item
			toolRoundIDs = append(toolRoundIDs, item.ItemID)
		}
	}
	if len(toolRoundIDs) == 0 {
		return byOperation
	}
	events, err := reader.GoalControlEventsForInboxItems(ctx, cmd.ConversationID, toolRoundIDs)
	if err != nil {
		cause, _ := diag.RedactOperatorSummary(err.Error())
		a.logWith(cmd.OperationID, cmd.TraceID).Warn("message: goal control decision history unavailable", "effect", "goal control decision history is omitted from this turn's context",
			"receipt", true, "decision_point", "goal_control_history", "operation_id", cmd.OperationID, "conversation_id", cmd.ConversationID,
			"source", "continuation_decisions", "cause_type", typedCauseType(err), "cause", cause,
			"tool_round_items", len(toolRoundIDs))
		return byOperation
	}
	added, attached, unconfirmed := 0, 0, 0
	seenOperations := make(map[seam.OpaqueID]bool, len(history.Entries))
	for _, entry := range history.Entries {
		operation := entry.OperationID
		if operation == "" || !wanted[operation] || seenOperations[operation] {
			continue
		}
		seenOperations[operation] = true
		for _, event := range events {
			matching := matchingDeliveredToolRoundItems(event, operation, byItem)
			if len(matching) == 0 {
				continue
			}
			delivery := summarizeGoalControlDelivery(matching)
			found := false
			for i := range byOperation[operation] {
				if byOperation[operation][i].DecisionID == event.DecisionID {
					byOperation[operation][i].Delivery = delivery
					found = true
					break
				}
			}
			if !found {
				copy := event
				copy.Delivery = delivery
				byOperation[operation] = append(byOperation[operation], copy)
				added++
			}
			attached++
			if delivery.State == "delivery_unconfirmed" {
				unconfirmed++
			}
		}
	}
	if added > 0 || attached > 0 {
		a.logWith(cmd.OperationID, cmd.TraceID).Info("message: goal control history reconstructed",
			"decision_point", "goal_control_history", "source", "delivered_tool_round_inbox",
			"operation_count", len(operations), "candidate_item_count", len(toolRoundIDs),
			"event_count", added, "attached_count", attached, "unconfirmed_count", unconfirmed)
	}
	return byOperation
}

func matchingDeliveredToolRoundItems(event seam.GoalControlEvent, operation seam.OpaqueID, items map[seam.OpaqueID]seam.InboxItem) []seam.InboxItem {
	var matched []seam.InboxItem
	for _, id := range event.InboxItemIDs {
		item, ok := items[id]
		if ok && item.OperationID == operation {
			matched = append(matched, item)
		}
	}
	return matched
}

func summarizeGoalControlDelivery(items []seam.InboxItem) *seam.GoalControlDelivery {
	for _, item := range items {
		if item.State == "failed" && item.Cause == "provider_handoff_unconfirmed" {
			return &seam.GoalControlDelivery{State: "delivery_unconfirmed", Cause: item.Cause}
		}
	}
	return &seam.GoalControlDelivery{State: "delivered"}
}
