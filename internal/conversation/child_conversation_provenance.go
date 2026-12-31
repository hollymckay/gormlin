package conversation

import (
	"context"
	"log/slog"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type committedRollovers struct {
	predecessors map[seam.OpaqueID]seam.ContextRollover
	successors   map[seam.OpaqueID]seam.ContextRollover
}

// readCommittedRollovers indexes the committed links the hub holds by
// predecessor and by successor. Should two records name the same
// conversation, the one added to hub.rolloverOrder last is used (order, not
// record times).
func readCommittedRollovers() committedRollovers {
	out := committedRollovers{predecessors: map[seam.OpaqueID]seam.ContextRollover{}, successors: map[seam.OpaqueID]seam.ContextRollover{}}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, id := range hub.rolloverOrder {
		record := hub.rollovers[id]
		if record == nil || record.view.Phase != "committed" || record.view.Successor == nil {
			continue
		}
		v := record.view
		if old, ok := out.predecessors[v.Predecessor.ConversationID]; ok {
			slog.Debug("committed rollovers share a predecessor; the last added is used", "module", "conversation",
				"conversation_id", v.Predecessor.ConversationID, "replaced_command_id", old.CommandID, "command_id", v.CommandID)
		}
		if old, ok := out.successors[v.Successor.ConversationID]; ok {
			slog.Debug("committed rollovers share a successor; the last added is used", "module", "conversation",
				"conversation_id", v.Successor.ConversationID, "replaced_command_id", old.CommandID, "command_id", v.CommandID)
		}
		out.predecessors[v.Predecessor.ConversationID] = v
		out.successors[v.Successor.ConversationID] = v
	}
	return out
}

// Parent coordinates alone do not distinguish forks from spawned children.
// Check only the requested chat and its committed predecessors.
func (s *Store) spawnedChildConversation(ctx context.Context, id seam.OpaqueID) (bool, error) {
	chain, err := recordedConversationPredecessors(ctx, id)
	if err != nil {
		return false, err
	}
	for _, chat := range chain {
		admissions, err := s.childChatAdmissions(chat)
		if err != nil || len(admissions) > 0 {
			return len(admissions) > 0, err
		}
	}
	return false, nil
}

// recordedConversationPredecessors walks the committed rollover links back
// from the exact active conversation: the conversation first, then each
// predecessor. A link back to a conversation already walked ends the walk.
// The error is always nil; the signature is kept for its callers.
func recordedConversationPredecessors(_ context.Context, active seam.OpaqueID) ([]seam.OpaqueID, error) {
	if active == "" {
		return nil, nil
	}
	// The hub indexes committed successors when it publishes their bootstraps.
	// Walk only this lineage under the lock, including the usual one-chat case.
	hub.mu.Lock()
	defer hub.mu.Unlock()
	chain := []seam.OpaqueID{active}
	for current := active; ; {
		entry := hub.rollovers[hub.bootstraps[current].command]
		if entry == nil || entry.view.Phase != "committed" {
			return chain, nil
		}
		record := entry.view
		next := record.Predecessor.ConversationID
		if slices.Contains(chain, next) {
			noteRolloverOnce(slog.LevelWarn, "predecessor_cycle\x00"+string(active)+"\x00"+string(next), "conversation.context_rollover.chain_returns",
				"conversation_id", active, "ended_at", current, "returns_to", next, "command_id", record.CommandID,
				"effect", "the predecessors walked so far are used; the walk ends where the links return")
			return chain, nil
		}
		chain = append(chain, next)
		current = next
	}
}
