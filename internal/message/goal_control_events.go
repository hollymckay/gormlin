package message

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Authority) goalControlReader() seam.GoalControlEventAuthority {
	reader, _ := a.goalContinuations.(seam.GoalControlEventAuthority)
	return reader
}

func (a *Authority) goalInboxControlEvents(ctx context.Context, job *dispatchJob) ([]seam.GoalControlEvent, error) {
	reader := a.goalControlReader()
	if reader == nil {
		return nil, nil
	}
	// A replay uses the exact saved admission, even after another lifecycle
	// action. The current state/last activation is not this turn's cause.
	if saved, err := reader.GoalControlEventsForOperation(ctx, job.cmd.ConversationID, job.op.operationID); err != nil || len(saved) > 0 {
		return saved, err
	}
	ids := make([]seam.OpaqueID, 0, len(job.cmd.InboxBatch))
	for _, item := range job.cmd.InboxBatch {
		ids = append(ids, item.ItemID)
	}
	return reader.GoalControlEventsForInboxItems(ctx, job.cmd.ConversationID, ids)
}

// mergeToolRoundGoalControlEvents carries saved control facts for items that
// join an already-running operation at a tool boundary. The operation's goal
// snapshot is immutable; these are detached lifecycle facts only.
func (a *Authority) mergeToolRoundGoalControlEvents(ctx context.Context, job *dispatchJob, items []seam.InboxItem) {
	if job == nil || job.op == nil || len(items) == 0 {
		return
	}
	if a.goalControlReader() == nil {
		return
	}
	target := currentOrdinaryTarget(a, job)
	if target.OperationID == "" {
		a.logWith(job.op.operationID, job.op.traceID).Warn("message: tool-round goal control scope unavailable", "effect", "goal control events for this tool round are not applied",
			"decision_point", "goal_control_tool_round", "cause", "live_target_unregistered",
			"item_count", len(items))
		return
	}
	ids := make([]seam.OpaqueID, 0, len(items))
	accepted := make(map[seam.OpaqueID]bool, len(items))
	for _, item := range items {
		if item.ItemID == "" || item.ConversationID != job.cmd.ConversationID ||
			item.OperationID != job.op.operationID || item.Boundary != "tool_round" || item.State != "preparing" {
			continue
		}
		accepted[item.ItemID] = true
		ids = append(ids, item.ItemID)
	}
	if len(ids) == 0 {
		return
	}
	events, err := a.adoptDeliveredGoals(ctx, job.cmd.ConversationID, job.op.operationID, ids)
	if err != nil {
		a.logWith(job.op.operationID, job.op.traceID).Warn("message: tool-round goal control read unavailable", "effect", "goal control events for this tool round are not applied",
			"decision_point", "goal_control_tool_round", "cause_type", fmt.Sprintf("%T", err),
			"cause", err.Error(), "item_count", len(ids))
		return
	}
	seen := make(map[seam.OpaqueID]bool, len(job.op.goalControlEvents)+len(events))
	for _, event := range job.op.goalControlEvents {
		seen[event.DecisionID] = true
	}
	added := 0
	for _, event := range events {
		if event.DecisionID == "" || seen[event.DecisionID] || !eventMatchesInboxItems(event, accepted) {
			continue
		}
		job.op.goalControlEvents = append(job.op.goalControlEvents, event)
		seen[event.DecisionID] = true
		added++
	}
	if added > 0 {
		a.logWith(job.op.operationID, job.op.traceID).Info("message: tool-round goal control merged",
			"decision_point", "goal_control_tool_round", "event_count", added, "item_count", len(ids),
			"operation_id", job.op.operationID)
	}
}

// adoptDeliveredGoals reads the goal events of items a running turn just took. A
// turn that began under no goal then runs under the goal that woke it: its wake
// is spent, so this turn's end is what continues the goal.
func (a *Authority) adoptDeliveredGoals(ctx context.Context, conversation, operation seam.OpaqueID, ids []seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	reader := a.goalControlReader()
	if reader == nil {
		return nil, nil
	}
	events, err := reader.GoalControlEventsForInboxItems(ctx, conversation, ids)
	if err != nil {
		a.log.Warn("message: goal of a delivered item unreadable", "module", "message", "decision_point", "goal_adoption", "operation_id", operation,
			"cause", err.Error(), "effect", "a goal this item woke is not continued by this turn's end")
		return nil, err
	}
	if adopter, ok := a.goalExecutions.(interface {
		AdoptDeliveredGoal(goal, operation, conversation seam.OpaqueID) error
	}); ok {
		for _, event := range events {
			if err := adopter.AdoptDeliveredGoal(event.GoalID, operation, conversation); err != nil {
				a.log.Warn("message: goal not adopted by the turn that took its wake", "module", "message", "decision_point", "goal_adoption",
					"goal_id", event.GoalID, "operation_id", operation, "cause", err.Error(), "effect", "this turn's end does not continue the goal")
			}
		}
	}
	return events, nil
}

func eventMatchesInboxItems(event seam.GoalControlEvent, accepted map[seam.OpaqueID]bool) bool {
	for _, id := range event.InboxItemIDs {
		if accepted[id] {
			return true
		}
	}
	return false
}

func (a *Authority) retainGoalControlAdmissions(ctx context.Context, job *dispatchJob, captured seam.GoalExecutionCaptureReply) error {
	if !captured.Selected && captured.Reason != "multiple_active_goals" {
		// A Resume can join ordinary input and then be superseded by Pause
		// before admission. Deliver that input, but do not turn the old cause
		// into current authority for a goal that was not admitted as active.
		job.op.goalControlEvents = nil
		return nil
	}
	if len(job.op.goalControlEvents) == 0 {
		return nil
	}
	for _, event := range job.op.goalControlEvents {
		itemID := matchingGoalControlItem(event, job.cmd.InboxBatch)
		if itemID == "" {
			return fmt.Errorf("goal control event has no exact item in its admitted inbox batch")
		}
		revision := event.GoalRevision
		if captured.Selected && captured.Snapshot.GoalID == event.GoalID {
			revision = captured.Snapshot.GoalRevision
		}
		admission := seam.GoalContinuationAdmission{GoalID: event.GoalID, DecisionID: event.DecisionID,
			GoalRevision: revision, InboxItemID: itemID, OperationID: job.op.operationID, ReceiptID: job.receiptID}
		if err := a.goalContinuations.RecordGoalContinuationAdmission(ctx, admission); err != nil {
			return err
		}
	}
	// Keep only the owner-reconstructed, persisted per-operation view. The
	// same list is reused on all redispatches, never inferred from prose.
	events, err := a.goalControlReader().GoalControlEventsForOperation(ctx, job.cmd.ConversationID, job.op.operationID)
	if err != nil {
		return err
	}
	job.op.goalControlEvents = events
	for _, event := range events {
		a.logWith(job.op.operationID, job.op.traceID).Info("message: host goal control captured",
			"decision_point", "goal_control_capture", "kind", event.Kind, "goal_id", event.GoalID,
			"goal_revision", event.GoalRevision, "decision_id", event.DecisionID,
			"boundary_command_id", event.BoundaryCommandID, "boundary_operation_id", event.BoundaryOperationID,
			"source_item_count", len(event.InboxItemIDs))
	}
	return nil
}

func matchingGoalControlItem(event seam.GoalControlEvent, batch []seam.InboxItem) seam.OpaqueID {
	for _, item := range batch {
		for _, id := range event.InboxItemIDs {
			if id == item.ItemID {
				return id
			}
		}
	}
	return ""
}

func (a *Authority) goalControlHistory(ctx context.Context, history seam.Transcript, cmd seam.SendCommand) (map[seam.OpaqueID][]seam.GoalControlEvent, error) {
	reader := a.goalControlReader()
	if reader == nil {
		return nil, nil
	}
	seen := map[seam.OpaqueID]bool{}
	ids := make([]seam.OpaqueID, 0, len(history.Entries))
	for _, entry := range history.Entries {
		if entry.OperationID != "" && !seen[entry.OperationID] {
			seen[entry.OperationID] = true
			ids = append(ids, entry.OperationID)
		}
	}
	byOperation, err := reader.GoalControlEventsForOperations(ctx, cmd.ConversationID, ids)
	if err != nil {
		return nil, fmt.Errorf("read goal control events for prior operations: %w", err)
	}
	return a.mergeDeliveredToolRoundHistory(ctx, history, cmd, ids, byOperation, reader), nil
}
