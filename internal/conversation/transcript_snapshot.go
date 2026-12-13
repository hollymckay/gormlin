package conversation

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/settingsfile"
)

// ReadTranscriptSnapshot reads durable dump fields without opening runtime
// authorities, registering global stores, recovering rollovers, or writing files.
// An empty conversationID selects the persisted standing main route. An explicit
// ID reads that exact active transcript without consulting the main route.
// Checkpoints affect provider context, not the full committed transcript dumped
// here; neither they nor process-local continuation state are loaded or replayed.
func ReadTranscriptSnapshot(ctx context.Context, root, conversationID string) (Transcript, error) {
	if err := ctx.Err(); err != nil {
		return Transcript{}, err
	}
	filesRoot, err := filestore.New(root, nil) // constructor only validates the path
	if err != nil {
		return Transcript{}, err
	}
	if conversationID == "" {
		routes := map[string]string{}
		if _, err = settingsfile.New(filesRoot, nil).Read(sectionStandingRoutes, &routes); err != nil {
			return Transcript{}, fmt.Errorf("read standing main route: %w", err)
		}
		conversationID = routes[StandingAgentID]
		if conversationID == "" {
			return Transcript{}, errors.New("standing main route is missing; read-only dump does not initialize a conversation")
		}
	}
	folder := &TranscriptFiles{root: filepath.Join(root, "transcripts"), quiet: true}
	path, id, err := folder.path(conversationID)
	if err != nil {
		return Transcript{}, err
	}
	state, _, err := folder.readTranscriptWindow(ctx, path, conversationID, id)
	if err != nil {
		return Transcript{}, err
	}
	files := folder.viewOf(conversationID, state)
	// The same fact fallback and message projection used by normal reads operate
	// on this one captured file. No second ledger or reconstructed messages exist.
	var rollover rolloverFact
	if _, err := files.ReadFact(ctx, conversationID, factRollover, &rollover); err != nil {
		return Transcript{}, err
	}
	var owner ConversationRoot
	found, err := files.ReadFact(ctx, conversationID, factRoot, &owner)
	if err != nil {
		return Transcript{}, err
	}
	if !found || owner.StandingAgentID == "" {
		return Transcript{}, snapshotIncomplete(conversationID, rollover, "root")
	}
	head, messages, err := files.committedSnapshot(ctx, conversationID)
	if err != nil {
		var missing *NotFoundError
		if errors.As(err, &missing) {
			return Transcript{}, snapshotIncomplete(conversationID, rollover, "head")
		}
		return Transcript{}, err
	}

	return Transcript{ConversationID: conversationID, StandingAgentID: owner.StandingAgentID,
		HeadID: head.HeadID, Generation: head.Generation, Messages: messages}, nil
}

func snapshotIncomplete(id string, rollover rolloverFact, missing string) error {
	if rollover.View.Phase == "committed" {
		return fmt.Errorf("conversation %q has committed rollover %q but no durable %s; read-only dump did not settle its successor", id, rollover.View.CommandID, missing)
	}
	return fmt.Errorf("conversation %q has no durable %s; read-only dump did not initialize or repair it", id, missing)
}
