package conversation

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) ReadGoalAcceptedWork(ctx context.Context, query seam.GoalAcceptedWorkQuery) (seam.GoalAcceptedWorkHistory, error) {
	out := seam.GoalAcceptedWorkHistory{ObservedAt: time.Now().UTC()}
	if s == nil || query.GoalID == "" {
		return out, fmt.Errorf("conversation: exact goal work scope is required")
	}
	target := query.Target
	if target.StandingAgentID == "" ||
		(target.ChainState != "original" && target.ChainState != "current" && target.ChainState != "committed_successors") {
		out.Reason = "goal target chain is incomplete"
		return out, nil
	}
	coordinates, complete := targetChainCoordinates(target)
	if !complete {
		out.Reason = "goal target chain differs from its retained links"
		return out, nil
	}
	conversationIDs := make([]seam.OpaqueID, len(coordinates))
	for i, coordinate := range coordinates {
		conversationIDs[i] = coordinate.ConversationID
	}
	unlock := lockAcceptedWork(conversationIDs...)
	defer unlock()
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		out.Reason = "durable conversation admission history is unavailable"
		return out, nil
	}
	operations := make(map[string]goalAcceptedOperation)
	if query.StartToken != "" {
		before := make(map[string]bool)
		var coverageErr error
		for index, coordinate := range coordinates {
			if index == 0 {
				coordinate = target.Original
			}
			if coverageErr = coveredGoalAdmissions(ctx, files, coordinate, query.GoalID, query.StartToken, index == 0, operations, before); coverageErr != nil {
				break
			}
		}
		if coverageErr == nil {
			// A journal intent whose durable write failed is still conservative
			// evidence unless it is known to precede the goal start marker.
			for _, in := range intentsWhere(func(in *dispatchIntent) bool {
				for _, coordinate := range coordinates {
					if in.ConversationID == string(coordinate.ConversationID) {
						return true
					}
				}
				return false
			}) {
				if !before[in.OperationID] {
					operations[in.OperationID] = goalAcceptedOperation{conversation: in.ConversationID}
				}
			}
			// The rollover owner may publish after this check; the observation
			// time precedes the check rather than claiming the later instant.
			out.Complete, out.AcceptedOperationCount, out.ObservedAt = true, uint64(len(operations)), time.Now().UTC()
			out.Reason = "target-chain admission history is covered by its durable start"
			return out, nil
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		s.log.Debug("goal.accepted_work.start_marker_unread", "module", "conversation", "goal_id", query.GoalID, "cause", coverageErr.Error(),
			"effect", "admissions are counted from the goal's starting generation instead")
		operations = make(map[string]goalAcceptedOperation)
	}
	// Without the start marker, the goal's place in its chat is the head it was
	// created on: an admission accepted at that conversation generation or later
	// came after it, whatever its wall-clock time. A successor chat began after.
	since := int64(target.Original.Generation)
	readFailed := false
	for index, coordinate := range coordinates {
		from := int64(0)
		if index == 0 {
			from = since
		}
		if err := collectGoalAdmissions(ctx, files, coordinate.ConversationID, from, operations); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			readFailed = true
			s.log.Warn("goal.accepted_work.history_incomplete", "module", "conversation", "goal_id", query.GoalID,
				"conversation_id", coordinate.ConversationID, "cause_type", fmt.Sprintf("%T", err), "cause", err.Error())
		}
	}
	// The process journal can contain an accepted intent before its transcript
	// admission has been published. Merge it by operation identity so that
	// an admission already in both sources is counted once.
	for _, in := range intentsWhere(func(in *dispatchIntent) bool {
		for _, coordinate := range coordinates {
			if in.ConversationID == string(coordinate.ConversationID) {
				return true
			}
		}
		return false
	}) {
		if in.ConversationID == string(target.Original.ConversationID) && in.ExpectedGeneration < since {
			continue
		}
		if _, seen := operations[in.OperationID]; !seen {
			operations[in.OperationID] = goalAcceptedOperation{conversation: in.ConversationID}
		}
	}
	out.AcceptedOperationCount = uint64(len(operations))
	// Old transcript formats have no durable coverage watermark. A missing
	// admission is not proof that no operation was accepted, even if every
	// retained line was read. Do not make a complete-zero budget claim.
	out.Reason = "the transcript does not establish complete historical admission coverage"
	if readFailed {
		out.Reason = "durable conversation admission history could not be read completely"
	}
	s.log.Debug("goal.accepted_work.observed", "module", "conversation", "goal_id", query.GoalID,
		"target_conversations", len(coordinates), "counted_from_generation", since, "accepted_operations", out.AcceptedOperationCount,
		"complete", out.Complete, "reason", out.Reason)
	return out, nil
}

func targetChainCoordinates(target seam.GoalTarget) ([]seam.ConversationCoordinate, bool) {
	if !validCoverageCoordinate(target.Original, target.StandingAgentID) || !validCoverageCoordinate(target.Current, target.StandingAgentID) {
		return nil, false
	}
	coordinates := []seam.ConversationCoordinate{target.Original}
	seen := map[seam.OpaqueID]bool{target.Original.ConversationID: true}
	previous := target.Original
	for _, link := range target.SuccessorLinks {
		if link.RolloverCommandID == "" || link.Predecessor.ConversationID != previous.ConversationID ||
			link.Predecessor.StandingAgentID != target.StandingAgentID || !validCoverageCoordinate(link.Successor, target.StandingAgentID) ||
			seen[link.Successor.ConversationID] {
			return nil, false
		}
		coordinates = append(coordinates, link.Successor)
		previous = link.Successor
		seen[link.Successor.ConversationID] = true
	}
	if previous.ConversationID != target.Current.ConversationID || previous.StandingAgentID != target.Current.StandingAgentID {
		return nil, false
	}
	coordinates[len(coordinates)-1] = target.Current
	return coordinates, true
}

func validCoverageCoordinate(coordinate seam.ConversationCoordinate, standing seam.OpaqueID) bool {
	return coordinate.ConversationID != "" && coordinate.StandingAgentID == standing && coordinate.HeadID != "" && coordinate.Generation >= 0
}

var _ seam.GoalAcceptedWorkReader = (*Store)(nil)
