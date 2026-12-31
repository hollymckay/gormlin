package goals

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func cloneControl(e seam.GoalControlEvent) seam.GoalControlEvent {
	e.InboxItemIDs = slices.Clone(e.InboxItemIDs)
	e.Admission = cloneAdmission(e.Admission)
	if e.CommandReceipt != nil {
		r := *e.CommandReceipt
		e.CommandReceipt = &r
	}
	return e
}
func (s *Store) GoalControlEventsForInboxItems(ctx context.Context, conversation seam.OpaqueID, ids []seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	events := []seam.GoalControlEvent{}
	if len(ids) == 0 {
		return events, nil
	}
	if err := s.indexControl(ctx, conversation, "item", ids); err != nil {
		return nil, err
	}
	seen := make(map[*seam.GoalControlEvent]bool)
	s.attr.mu.Lock()
	for _, id := range ids {
		for _, event := range s.attr.items[id] {
			if !seen[event] {
				seen[event] = true
				events = append(events, cloneControl(*event))
			}
		}
	}
	s.attr.mu.Unlock()
	sortControlEvents(events)
	return events, nil
}
func (s *Store) GoalControlEventsForOperation(ctx context.Context, conversation, operation seam.OpaqueID) ([]seam.GoalControlEvent, error) {
	if operation == "" {
		return nil, fmt.Errorf("goals: exact operation id required")
	}
	all, err := s.GoalControlEventsForOperations(ctx, conversation, []seam.OpaqueID{operation})
	return all[operation], err
}
func (s *Store) GoalControlEventsForOperations(ctx context.Context, conversation seam.OpaqueID, operations []seam.OpaqueID) (map[seam.OpaqueID][]seam.GoalControlEvent, error) {
	result := make(map[seam.OpaqueID][]seam.GoalControlEvent, len(operations))
	if len(operations) == 0 {
		return result, nil
	}
	if err := s.indexControl(ctx, conversation, "operation", operations); err != nil {
		return nil, err
	}
	s.attr.mu.Lock()
	for _, id := range operations {
		if id != "" {
			result[id] = []seam.GoalControlEvent{}
			for _, event := range s.attr.operations[id] {
				result[id] = append(result[id], cloneControl(*event))
			}
		}
	}
	s.attr.mu.Unlock()
	for _, events := range result {
		sortControlEvents(events)
	}
	return result, nil
}

func (s *Store) controlEvents(g *goal) (events []seam.GoalControlEvent) {
	receipts := make(map[seam.OpaqueID]*seam.GoalReceipt, len(g.body.Receipts))
	for i := range g.body.Receipts {
		r := &g.body.Receipts[i]
		receipts[r.CommandID] = r
	}
	for _, d := range g.body.Decisions {
		items := decisionInboxIDs(d)
		if d.BoundaryCommandID != "" {
			receipt := receipts[d.BoundaryCommandID]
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
	return events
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

func (s *Store) indexControl(ctx context.Context, conversation seam.OpaqueID, kind string, keys []seam.OpaqueID) error {
	if conversation == "" {
		return fmt.Errorf("goals: conversation required for control lookup")
	}
	if err := s.indexWorking(ctx); err != nil {
		return err
	}
	return s.indexLinks(ctx, kind, keys...)
}
