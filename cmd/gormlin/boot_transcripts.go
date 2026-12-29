package main

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/homes"
)

// openBootTranscriptStore opens <data root>/transcripts before any window,
// recovery, or headless transcript consumer can read the opened homes. The
// folder is always the one inside the data root: a copied or moved profile
// reads its own transcripts, whatever folder an earlier run recorded. It does
// not read jobs; child assignments load separately (loadBootChildOrigins).
func openBootTranscriptStore(l *homes.Homes, cfg config.Config, profile bootProfile, log *slog.Logger) (*conversation.Store, error) {
	profileRoot, err := filepath.Abs(filepath.Clean(cfg.DataRoot))
	if err != nil {
		return nil, fmt.Errorf("resolve transcript profile: %w", err)
	}
	root := filepath.Join(profileRoot, "transcripts")
	store := conversation.NewStore(l, log)
	if err := store.EnableTranscriptFiles(root); err != nil {
		return nil, err
	}
	log.Info("transcript authority selected", "module", "conversation", "receipt", true,
		"authority", "plaintext-jsonl", "root", root)
	return store, nil
}

func loadBootChildOrigins(store *conversation.Store) error {
	return store.LoadChildOrigins()
}
