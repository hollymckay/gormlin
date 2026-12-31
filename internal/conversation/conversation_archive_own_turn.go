package conversation

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// actingTurnWrites reports whether the reply that asked for an archive or
// delete (a tool call of a running turn) is itself writing into the target's
// work lineage. Waiting for it inside its own tool call would never end.
func (s *Store) actingTurnWrites(ctx context.Context, cmd seam.ConversationArchiveCommand) (bool, error) {
	if cmd.ActingOperationID == "" {
		return false, nil
	}
	in, ok := dispatchIntentFor(string(cmd.ActingOperationID))
	if !ok || !in.Active {
		return false, nil
	}
	lineage, err := s.archiveWorkLineage(ctx, cmd.ConversationID)
	if err != nil {
		return false, fmt.Errorf("check work lineage: %w", err)
	}
	for _, owner := range lineage {
		if string(owner) == in.ConversationID {
			return true, nil
		}
	}
	return false, nil
}

// applyAfterOwnTurn answers an agent's archive or delete of the conversation its
// own running reply writes into: the action is applied by itself as soon as that
// reply finishes (the same wait every archive and delete takes), and the tool
// call is answered now with AppliesAfterReply. The work lives in this process;
// if the host stops before the reply finishes, the action is not applied.
func (s *Store) applyAfterOwnTurn(ctx context.Context, cmd seam.ConversationArchiveCommand, action seam.ArchiveAction,
	facts conversationFacts, apply func(context.Context, seam.ConversationArchiveCommand) (seam.ConversationArchiveReply, error)) seam.ConversationArchiveReply {
	later := context.WithoutCancel(ctx)
	s.log.Info("conversation: "+string(action)+" applies after the asking reply", "module", "conversation", "receipt", true,
		"conversation_id", cmd.ConversationID, "by", cmd.By, "operation_id", cmd.ActingOperationID,
		"decision", "apply_after_reply", "cause", "asking_reply_writes_into_conversation")
	go func() {
		if _, err := apply(later, cmd); err != nil {
			s.log.Warn("conversation: "+string(action)+" after the asking reply did not apply", "module", "conversation",
				"conversation_id", cmd.ConversationID, "operation_id", cmd.ActingOperationID, "cause", err.Error())
		}
	}()
	return seam.ConversationArchiveReply{ConversationID: cmd.ConversationID, Action: action, Title: facts.Title,
		Kind: s.conversationKind(ctx, facts), AppliesAfterReply: true}
}
