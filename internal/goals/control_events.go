package goals

import (
	"context"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) GoalControlEventsForInboxItems(ctx context.Context, ids []seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	ids = uniqueControlIDs(ids)
	if len(ids) == 0 {
		return []seam.GoalControlEvent{}, nil
	}
	requested := make(map[seam.OpaqueID]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	events, err := s.controlEventsWhere(func(d seam.GoalContinuationDecision) bool {
		for _, id := range decisionInboxIDs(d) {
			if requested[id] {
				return true
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	filtered := events[:0]
	for _, event := range events {
		for _, id := range event.InboxItemIDs {
			if requested[id] {
				filtered = append(filtered, event)
				break
			}
		}
	}
	sortControlEvents(filtered)
	return filtered, nil
}

func (s *Store) GoalControlEventsForOperation(ctx context.Context, operation seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	if operation == "" {
		return nil, fmt.Errorf("goals: exact operation id required")
	}
	all, err := s.GoalControlEventsForOperations(ctx, []seam.OpaqueID{operation})
	return all[operation], err
}

func (s *Store) GoalControlEventsForOperations(ctx context.Context, operations []seam.OpaqueID) (map[seam.OpaqueID][]seam.GoalControlEvent, error) {
	operations = uniqueControlIDs(operations)
	result := make(map[seam.OpaqueID][]seam.GoalControlEvent, len(operations))
	wanted := make(map[seam.OpaqueID]bool, len(operations))
	for _, id := range operations {
		result[id] = []seam.GoalControlEvent{}
		wanted[id] = true
	}
	if len(operations) == 0 {
		return result, nil
	}
	events, err := s.controlEventsWhere(func(d seam.GoalContinuationDecision) bool {
		return d.Admission != nil && wanted[d.Admission.OperationID]
	})
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		if event.Admission != nil {
			result[event.Admission.OperationID] = append(result[event.Admission.OperationID], event)
		}
	}
	for _, id := range operations {
		sortControlEvents(result[id])
	}
	return result, nil
}

// controlEventsWhere builds control events from every goal's decisions that
// match, resolving a command-bounded decision's receipt within its own goal.
func (s *Store) controlEventsWhere(match func(seam.GoalContinuationDecision) bool) ([]seam.GoalControlEvent, error) {
	goals, err := s.withLists("decisions", "receipts", "children")
	if err != nil {
		return nil, err
	}
	events := []seam.GoalControlEvent{}
	for _, g := range goals {
		for _, d := range g.body.Decisions {
			if !match(d) {
				continue
			}
			items := decisionInboxIDs(d)
			if d.BoundaryCommandID != "" {
				var receipt *seam.GoalReceipt
				for i := range g.body.Receipts {
					if g.body.Receipts[i].CommandID == d.BoundaryCommandID {
						receipt = &g.body.Receipts[i]
					}
				}
				if receipt == nil {
					// A command job's end, a check-in, a provider retry and a boot's restart turn are the
					// host's own automatic continuations, keyed by a job id or a command id the host made up
					// (goalruntime check_in.go), never a saved lifecycle command. The event is what the
					// admitting turn writes its admission from (message retainGoalControlAdmissions).
					if (childJobBoundary(g, d) || hostTimedContinuation(d)) && len(items) > 0 {
						events = append(events, seam.GoalControlEvent{Kind: seam.GoalControlAutomaticContinuation, GoalID: d.GoalID,
							GoalRevision: d.GoalRevision, DecisionID: d.DecisionID, InboxItemIDs: items,
							BoundaryCommandID: d.BoundaryCommandID, Admission: cloneAdmission(d.Admission)})
					} else if d.InboxBinding != nil && d.Admission == nil {
						s.logWarn("goal continuation admission not recordable", "goal_id", d.GoalID, "decision_id", d.DecisionID,
							"inbox_item_id", d.InboxBinding.InboxItemID, "boundary_command_id", d.BoundaryCommandID, "reason", d.Reason,
							"cause", "command_boundary_without_receipt", "effect", "the turn that takes this inbox item records no admission on its decision")
					}
					continue
				}
				kind, eligible := controlCommandKind(*receipt)
				if !eligible || len(items) == 0 {
					continue
				}
				view := controlReceiptView(*receipt)
				events = append(events, seam.GoalControlEvent{Kind: kind, GoalID: receipt.GoalID, GoalRevision: d.GoalRevision,
					DecisionID: d.DecisionID, InboxItemIDs: items, BoundaryCommandID: d.BoundaryCommandID,
					CommandReceipt: &view, Admission: cloneAdmission(d.Admission)})
				continue
			}
			if d.BoundaryOperationID == "" || len(items) == 0 ||
				(d.Outcome != seam.GoalBoundaryContinueReady && d.Outcome != seam.GoalBoundaryJoinInbox) {
				continue
			}
			events = append(events, seam.GoalControlEvent{Kind: seam.GoalControlAutomaticContinuation, GoalID: d.GoalID,
				GoalRevision: d.GoalRevision, DecisionID: d.DecisionID, InboxItemIDs: items,
				BoundaryOperationID: d.BoundaryOperationID, Admission: cloneAdmission(d.Admission)})
		}
	}
	return events, nil
}

func controlCommandKind(r seam.GoalReceipt) (seam.GoalControlEventKind, bool) {
	switch r.Action {
	case seam.GoalCreate:
		// An agent-set create (AgentAuthority) is a control command too: its
		// kickoff continuation belongs to this goal.
		if r.Actor == seam.GoalActorOperator || (r.Actor == seam.GoalActorPrimaryAgent && (r.SourceHumanMessage != "" || r.AgentAuthority != nil)) {
			return seam.GoalControlCreated, true
		}
	case seam.GoalResume:
		// An agent resuming a pause it made itself carries no human message; its kickoff continuation still belongs to this goal.
		if r.Actor == seam.GoalActorOperator || (r.Actor == seam.GoalActorPrimaryAgent && (r.SourceHumanMessage != "" || r.ActorAgentID != "")) {
			return seam.GoalControlResumed, true
		}
	case seam.GoalRevise:
		if r.Actor == seam.GoalActorOperator || (r.Actor == seam.GoalActorPrimaryAgent && r.SourceHumanMessage != "") {
			return seam.GoalControlRevised, true
		}
	case seam.GoalProgressAction:
		if r.Actor == seam.GoalActorOperator || r.Actor == seam.GoalActorPrimaryAgent {
			return seam.GoalControlProgressed, true
		}
	}
	return "", false
}

func controlReceiptView(r seam.GoalReceipt) seam.GoalControlCommandReceipt {
	return seam.GoalControlCommandReceipt{ReceiptID: r.ReceiptID, CommandID: r.CommandID, GoalID: r.GoalID,
		Revision: r.Revision, Action: r.Action, Actor: r.Actor, SourceHumanMessageID: r.SourceHumanMessage}
}

func decisionInboxIDs(d seam.GoalContinuationDecision) []seam.OpaqueID {
	items := append([]seam.OpaqueID(nil), d.ExistingInboxItems...)
	if d.InboxBinding != nil {
		items = append(items, d.InboxBinding.InboxItemID)
	}
	if d.Admission != nil {
		items = append(items, d.Admission.InboxItemID)
	}
	return uniqueControlIDs(items)
}

func cloneAdmission(a *seam.GoalContinuationAdmission) *seam.GoalContinuationAdmission {
	if a == nil {
		return nil
	}
	copy := *a
	return &copy
}

func uniqueControlIDs(ids []seam.OpaqueID) []seam.OpaqueID {
	seen := make(map[seam.OpaqueID]bool, len(ids))
	out := make([]seam.OpaqueID, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func sortControlEvents(events []seam.GoalControlEvent) {
	sort.Slice(events, func(i, j int) bool {
		if events[i].GoalID != events[j].GoalID {
			return events[i].GoalID < events[j].GoalID
		}
		return events[i].DecisionID < events[j].DecisionID
	})
}

var _ seam.GoalControlEventAuthority = (*Store)(nil)
