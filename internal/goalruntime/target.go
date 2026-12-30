package goalruntime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type targetResolver struct{ reader *conversation.Store }

func NewTargetResolver(reader *conversation.Store) seam.GoalTargetResolver {
	return targetResolver{reader: reader}
}

func (r targetResolver) ResolveGoalTarget(ctx context.Context, principal, standing seam.OpaqueID, original seam.ConversationCoordinate) (seam.GoalTarget, error) {
	if r.reader == nil {
		return seam.GoalTarget{}, fmt.Errorf("goal target resolver is unavailable")
	}
	if standing == "" || original.ConversationID == "" || original.StandingAgentID != standing {
		return seam.GoalTarget{}, fmt.Errorf("goal target identity is incomplete")
	}
	current := original
	links := make([]seam.GoalTargetSuccessor, 0, 2)
	seen := map[seam.OpaqueID]bool{current.ConversationID: true}
	for {
		rollover, err := r.reader.ReadContextSuccessor(ctx, current.ConversationID)
		if err != nil {
			return seam.GoalTarget{}, fmt.Errorf("read committed goal successor: %w", err)
		}
		// Follow the chat the goal's conversation actually continues into. Only a committed rollover
		// names a successor; one still being prepared leaves the goal in the chat it is in now.
		if rollover.Phase != "committed" || rollover.Successor == nil || rollover.Successor.ConversationID == "" {
			break
		}
		if rollover.Successor.StandingAgentID != standing {
			return seam.GoalTarget{}, fmt.Errorf("the goal's chat %s continues into a chat of another agent", current.ConversationID)
		}
		if seen[rollover.Successor.ConversationID] {
			slog.Default().Warn("goal target successor chain returns to a chat already walked", "module", "goals",
				"conversation_id", current.ConversationID, "returns_to", rollover.Successor.ConversationID,
				"effect", "the goal follows the chats walked so far")
			break
		}
		links = append(links, seam.GoalTargetSuccessor{RolloverCommandID: rollover.CommandID, Predecessor: rollover.Predecessor, Successor: *rollover.Successor, CommittedAt: rollover.UpdatedAt})
		current = *rollover.Successor
		seen[current.ConversationID] = true
	}
	latest, err := r.reader.ReadConversationCoordinate(ctx, current.ConversationID)
	if err != nil {
		place, lookupErr := r.reader.PlaceConversation(ctx, current.ConversationID)
		if lookupErr != nil {
			return seam.GoalTarget{}, fmt.Errorf("locate goal chat %s: %w", current.ConversationID, lookupErr)
		}
		if place == conversation.ConversationPlacementArchived {
			return seam.GoalTarget{}, fmt.Errorf("the goal's chat %s was archived; move the goal to an open chat (Goals, Move to this chat) or unarchive it", current.ConversationID)
		}
		return seam.GoalTarget{}, fmt.Errorf("read current goal target: %w", err)
	}
	if latest.StandingAgentID != standing {
		return seam.GoalTarget{}, fmt.Errorf("the goal's chat %s belongs to another agent", current.ConversationID)
	}
	state := "current"
	if len(links) > 0 {
		state = "committed_successors"
	}
	return seam.GoalTarget{PrincipalID: principal, StandingAgentID: standing, Original: original, Current: latest,
		SuccessorLinks: links, ChainState: state}, nil
}

func (r targetResolver) GoalPredecessors(ctx context.Context, id seam.OpaqueID) ([]seam.OpaqueID, error) {
	chain := []seam.OpaqueID{id}
	for r.reader != nil {
		link, err := r.reader.ReadContextPredecessor(ctx, id)
		if err != nil {
			return nil, err
		}
		id = link.Predecessor.ConversationID
		if link.Phase != "committed" || id == "" || slices.Contains(chain, id) {
			break
		}
		chain = append(chain, id)
	}
	return chain, nil
}
