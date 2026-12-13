package conversation

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.TranscriptAfterReader = (*Store)(nil)

// LoadTranscriptAfter is LoadTranscript for a turn that starts from a saved
// context summary covering generation floor: only the generations above floor
// are copied and decoded, plus the newest one at or below it (kept so the last
// message and its time stay exact). The returned transcript carries
// HistoryFloor so nothing can send it without that summary. floor <= 0, or a
// store without transcript files, reads every entry.
func (s *Store) LoadTranscriptAfter(ctx context.Context, conversationID seam.OpaqueID, floor int) (seam.Transcript, error) {
	if floor <= 0 || s.transcriptFiles == nil {
		return s.LoadTranscript(ctx, conversationID)
	}
	began := time.Now()
	t, total, err := loadTranscriptAfter(ctx, string(conversationID), int64(floor), s.transcriptFiles)
	if err != nil {
		return seam.Transcript{}, err
	}
	out, err := transcriptToSeam(t)
	if err != nil {
		return seam.Transcript{}, err
	}
	out.HistoryFloor = floor
	if s.log != nil {
		s.log.Info("conversation transcript read after saved summary", "module", "conversation",
			"conversation_id", conversationID, "floor_generation", floor, "head_generation", t.Generation,
			"committed_messages", total, "messages_read", len(t.Messages), "entries_read", len(out.Entries),
			"elapsed_ms", time.Since(began).Milliseconds(),
			"effect", "only the turns after the saved summary were copied and decoded")
	}
	return out, nil
}

// loadTranscriptAfter is loadTranscript with the floor applied to the copy.
// total is how many committed messages the conversation holds.
func loadTranscriptAfter(ctx context.Context, conversationID string, floor int64, files *TranscriptFiles) (Transcript, int, error) {
	head, messages, total, err := files.committedSnapshotAfter(ctx, conversationID, floor)
	if err != nil {
		return Transcript{}, 0, err
	}
	t, err := transcriptOf(ctx, files, conversationID, head, messages)
	if err != nil {
		return Transcript{}, 0, err
	}
	continuation, err := readContinuation(ctx, files, conversationID, head.HeadID, head.Generation)
	if err != nil {
		return Transcript{}, 0, fmt.Errorf("load continuation evidence: %w", err)
	}
	t.Continuation = continuation
	return t, total, nil
}

// committedSnapshotAfter is committedSnapshot for the generations a request
// still uses, each message a copy the caller owns. total counts every
// committed message, read or not, for the receipt.
func (f *TranscriptFiles) committedSnapshotAfter(ctx context.Context, conversationID string, floor int64) (Head, []Message, int, error) {
	return f.committedMessagesAfter(ctx, conversationID, true, "committed_snapshot_after", floor)
}

// keptFloorGeneration is the newest generation at or below floor among the
// committed lines, or 0 when floor <= 0 or none is.
func keptFloorGeneration(lines []transcriptFileLine, floor int64) int64 {
	if floor <= 0 {
		return 0
	}
	var keep int64
	for _, line := range lines {
		if g := line.Message.Generation; g <= floor && g > keep {
			keep = g
		}
	}
	return keep
}

// keptLineCount is how many committed lines a floored read copies.
func keptLineCount(lines []transcriptFileLine, floor, keep int64) int {
	if floor <= 0 {
		return len(lines)
	}
	n := 0
	for _, line := range lines {
		if g := line.Message.Generation; g > floor || g == keep {
			n++
		}
	}
	return n
}
