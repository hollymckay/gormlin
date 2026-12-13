package conversation

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// loadCoordinate reads only what a conversation's coordinate needs: the head fact and the
// root fact (owner). It never reads the messages or continuation evidence, so the
// scoped reads that only need the coordinate (frames, notices, model choice, inbox, context
// status) stay cheap however long the conversation is.
func loadCoordinate(ctx context.Context, l *homes.Homes, conversationID string) (headID string, generation int64, standingAgentID string, err error) {
	files, _, err := transcriptFilesForAuthority(ctx, l)
	if err != nil {
		return "", 0, "", err
	}
	return loadCoordinateFrom(ctx, files, conversationID)
}

// loadCoordinateFrom is loadCoordinate over one transcript file set: the active folder, or the archive view.
//
// A conversation the parse cache does not hold is answered from its saved summary
// when the summary still describes the transcript file (same size and time): a
// tab that is listed or resumed but not opened costs one stat and one small
// file, never a parse of a transcript that can be tens of megabytes. Otherwise
// the transcript is parsed (logged as 'conversation transcript parsed' with
// reason coordinate) and the summary is saved again so the next read does not
// parse.
func loadCoordinateFrom(ctx context.Context, files *TranscriptFiles, conversationID string) (headID string, generation int64, standingAgentID string, err error) {
	if files == nil {
		return "", 0, "", errors.New("conversation transcript files are not open")
	}
	if err := ctx.Err(); err != nil {
		return "", 0, "", err
	}
	if head, owner, ok := files.summaryCoordinate(conversationID); ok {
		slog.Default().Debug("conversation coordinate read from summary", "module", string(seam.ModuleConversation),
			"conversation_id", conversationID, "head_id", head.HeadID, "generation", head.Generation)
		return head.HeadID, head.Generation, owner, nil
	}
	head, owner, err := files.parsedCoordinate(conversationID)
	if err != nil {
		return "", 0, "", err
	}
	return head.HeadID, head.Generation, owner, nil
}

// parsedCoordinate is the head and owner from the parsed transcript, read under
// one hold of the conversation's lock. When this read had to parse the file,
// the summary is made from that same parse and saved, so the next coordinate
// read is answered by the summary.
func (f *TranscriptFiles) parsedCoordinate(conversationID string) (Head, string, error) {
	unlock := f.lockConv(conversationID, "coordinate")
	state, path, _, parsed, err := f.stateParsed(conversationID)
	if err != nil {
		unlock()
		return Head{}, "", err
	}
	head, owner, err := coordinateFromState(conversationID, state)
	if err == nil && parsed {
		f.noteAppendedLocked(conversationID, path, state)
	}
	unlock()
	return head, owner, err
}

func coordinateFromState(conversationID string, state *transcriptFileState) (Head, string, error) {
	var head Head
	found, err := readStateFact(conversationID, state, factHead, &head)
	if err != nil {
		return Head{}, "", err
	}
	if !found {
		return Head{}, "", &NotFoundError{ConversationID: conversationID}
	}
	var root ConversationRoot
	if _, err := readStateFact(conversationID, state, factRoot, &root); err != nil {
		return Head{}, "", err
	}
	return head, root.StandingAgentID, nil
}

// summaryCoordinate is the conversation's committed head and owner from its
// summary, when the parse cache does not hold the transcript and a summary that
// states both describes the file as it is now. It never builds a summary (that
// is a parse); ok is false whenever the parse must answer.
func (f *TranscriptFiles) summaryCoordinate(conversationID string) (head Head, owner string, ok bool) {
	if f.openState(conversationID) != nil {
		return Head{}, "", false
	}
	path, _, err := f.path(conversationID)
	if err != nil {
		return Head{}, "", false
	}
	info, err := statTranscript(path)
	if err != nil {
		return Head{}, "", false
	}
	sum := f.savedSummary(conversationID, info)
	if sum == nil || sum.Unreadable != "" || sum.Head == nil || !sum.Root || sum.Owner == nil {
		return Head{}, "", false
	}
	return *sum.Head, *sum.Owner, true
}

// savedSummary is the summary held in memory for id when it describes the
// transcript as info does, else nil. It never reads the transcript.
func (f *TranscriptFiles) savedSummary(id string, info os.FileInfo) *transcriptSummary {
	b := f.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	if held := b.entries[id]; held.describes(info) {
		return held
	}
	return nil
}
