package conversation

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A missing or torn history cannot prove that an earlier delivery was never
// claimed. Retained predecessors may be in either transcript home.
func (s *Store) strictInboxClaimHistory(ctx context.Context, id seam.OpaqueID, factName string) ([]json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := s.archiveTranscriptView(id)
	if err != nil {
		return nil, err
	}
	defer files.lockConv(string(id), "inbox_claim_history")()
	path, transcriptID, err := files.path(string(id))
	if err != nil {
		return nil, err
	}
	began := time.Now()
	state, source, err := claimHistoryState(files, string(id), path, transcriptID)
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	for _, line := range state.ordered {
		if line.Kind == factKinds && line.Fact == factName {
			out = append(out, append(json.RawMessage(nil), line.Value...))
		}
	}
	level := slog.LevelDebug
	if source != "kept" {
		level = slog.LevelInfo
	}
	slog.Default().Log(context.Background(), level, "conversation claim history read", "module", string(seam.ModuleConversation),
		"conversation_id", id, "fact", factName, "source", source, "lines", len(state.ordered), "facts", len(out),
		"elapsed_ms", time.Since(began).Milliseconds())
	return out, nil
}

// claimHistoryState is the parsed transcript claim facts are read from: the
// kept one, when the plain file exists and the state is sure of the file's
// tail, else a strict read of the file. Every goal wake reparsed the whole
// transcript here under the conversation lock: 2465 ms at 11:14:38 and
// 2985 ms at 11:39:15 PT on 2026-12-08 for the 468 MB main chat, with every
// other reader of that chat waiting (gormlin_bugs:654). The kept state holds
// the same lines: this process's appends add to it after their bytes are
// written, and a torn tail or a failed write marks it uncertain.
func claimHistoryState(files *TranscriptFiles, id, _, _ string) (*transcriptFileState, string, error) {
	state, _, _, err := files.state(id)
	return state, "kept", err
}
