package conversation

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readMetaFrom is a conversation's last meta fact (title, title source,
// revision, root, parent, branch head) over one transcript file set, read the
// way loadCoordinateFrom reads the coordinate (coordinate_read.go).
//
// A conversation the parse cache does not hold is answered from its saved
// summary when the summary still describes the transcript file (same size and
// time) and states the conversation's list facts: those carry every field of
// the meta fact, decoded from the same line ReadFact would decode
// (factsOfState). The Board's Child agents roster reads this for every child
// on every page, so a roster over hundreds of children costs one stat and one
// small file per row, not a parse of every child's transcript.
//
// Otherwise the transcript is parsed once (meta is a set-once fact near the
// start of the file, so a newest-first chunk scan cannot stop early), and the
// summary made from that parse is saved so the next cold read answers from it.
func readMetaFrom(ctx context.Context, files *TranscriptFiles, conversationID string) (ConversationMeta, bool, error) {
	if files == nil {
		return ConversationMeta{}, false, errors.New("conversation transcript files are not open")
	}
	if err := ctx.Err(); err != nil {
		return ConversationMeta{}, false, err
	}
	meta, unused := files.summaryMeta(conversationID)
	if unused == "" {
		slog.Default().Debug("conversation meta read", "module", string(seam.ModuleConversation),
			"conversation_id", conversationID, "path", "summary", "revision", meta.Revision)
		return meta, true, nil
	}
	if unused == "no_transcript" {
		slog.Default().Debug("conversation meta read", "module", string(seam.ModuleConversation),
			"conversation_id", conversationID, "path", "no_transcript", "found", false)
		return ConversationMeta{}, false, nil
	}
	return files.tailMeta(ctx, conversationID, unused)
}

// summaryMeta is the meta fact from the conversation's saved summary. unused
// is empty when the summary answered, else why it could not: open (the parse
// cache holds the transcript, which answers without a scan), no_transcript
// (the file is absent: readMetaFrom answers not found without a parse),
// transcript_path_invalid or transcript_stat_failed (the id or the stat failed
// for another reason: the tail read surfaces that error instead of calling the
// chat gone), summary_missing_or_stale, transcript_unreadable or
// summary_no_facts (the transcript states no complete conversation; the tail
// scan says what it has).
func (f *TranscriptFiles) summaryMeta(conversationID string) (ConversationMeta, string) {
	if f.openState(conversationID) != nil {
		return ConversationMeta{}, "open"
	}
	path, _, err := f.path(conversationID)
	if err != nil {
		return ConversationMeta{}, "transcript_path_invalid"
	}
	info, err := statTranscript(path)
	if errors.Is(err, os.ErrNotExist) {
		return ConversationMeta{}, "no_transcript"
	}
	if err != nil {
		return ConversationMeta{}, "transcript_stat_failed"
	}
	sum := f.savedSummary(conversationID, info)
	switch {
	case sum == nil:
		return ConversationMeta{}, "summary_missing_or_stale"
	case sum.Unreadable != "":
		return ConversationMeta{}, "transcript_unreadable"
	case sum.Facts == nil || sum.FactsErr != nil:
		return ConversationMeta{}, "summary_no_facts"
	}
	facts := sum.Facts
	meta := ConversationMeta{Title: facts.Title, TitleSource: facts.TitleSource, Revision: facts.MetadataRevision, RootID: string(facts.Root)}
	if facts.Parent != nil {
		meta.ParentID = string(*facts.Parent)
	}
	if facts.BranchHead != nil {
		meta.BranchHeadID = string(*facts.BranchHead)
	}
	return meta, ""
}

// tailMeta is the meta fact from the parsed transcript, read under one hold
// of the conversation's lock. When this read had to parse the file, the
// summary is made from that same parse and saved, as parsedCoordinate does,
// so the next cold process answers from the summary instead of parsing again.
func (f *TranscriptFiles) tailMeta(ctx context.Context, conversationID, unused string) (ConversationMeta, bool, error) {
	if err := ctx.Err(); err != nil {
		return ConversationMeta{}, false, err
	}
	unlock := f.lockConv(conversationID, "read_meta")
	state, path, _, parsed, err := f.stateParsed(conversationID)
	if err != nil {
		unlock()
		return ConversationMeta{}, false, err
	}
	var meta ConversationMeta
	found, err := readFoldedFact(conversationID, state, factMeta, &meta)
	if parsed && err == nil && found {
		f.noteAppendedLocked(conversationID, path, state)
	}
	unlock()
	served := "open"
	if parsed {
		served = "parsed"
	}
	slog.Default().Debug("conversation meta read", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "path", served, "summary_unused", unused, "found", found, "revision", meta.Revision)
	return meta, found, err
}
