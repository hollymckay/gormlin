package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readHistoryEntry answers the history request that names one item: the page
// that carried it shortened its long tool results, and the operator asked for
// that item in full. The reply is the same item as the page projects it, with
// every result and the page's other conventions (no duplicate Response), and
// no older cursor.
func (s *Store) readHistoryEntry(ctx context.Context, request seam.ConversationHistoryRequest) (seam.ConversationHistoryPage, error) {
	attachment, err := historyAttachment(request.Endpoint, request.ConversationID, "")
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	files, err := settledFiles(s.transcriptFiles)
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	snapshot, err := files.captureHistoryEntry(ctx, attachment, request.ExpandEntryID)
	if err != nil {
		return seam.ConversationHistoryPage{}, err
	}
	snapshot.full = true
	return s.historyPage(attachment.ConversationID, snapshot)
}

func historyEntryMissing() error {
	return journalError(seam.CodeProtocolUnqualified, "history_entry_missing", "That part of the conversation could not be found in the saved history. Refresh this conversation to try again.")
}

// captureHistoryEntry selects the one group an entry id names, reading the
// transcript back from its end until that group is in hand.
func (f *TranscriptFiles) captureHistoryEntry(ctx context.Context, attachment seam.ConversationAttachment, entryID string) (historySnapshot, error) {
	var out historySnapshot
	if err := ctx.Err(); err != nil {
		return out, err
	}
	conversationID := string(attachment.ConversationID)
	defer f.lockConv(conversationID, "history_entry")()
	group, read, err := f.readHistoryEntryGroup(ctx, conversationID, entryID)
	out.read = read
	if err != nil {
		return out, err
	}
	out.groups = []historyGroup{group}
	return out, nil
}
