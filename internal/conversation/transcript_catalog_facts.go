package conversation

import (
	"context"
	"errors"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// catalogFactsMemo is a conversation's list facts as derived from its parsed
// transcript at a line count. Lines are only appended to a parsed transcript
// and a transcript read again from disk is a new state, so facts kept at the
// state's current line count are the facts its lines state.
type catalogFactsMemo struct {
	lines int
	facts conversationFacts
	err   error
}

// catalogTrace counts what one list read did with each transcript.
type catalogTrace struct {
	listed    int // transcript files listed
	loaded    int // transcripts parsed from disk by this read
	computed  int // conversations whose facts were derived again
	kept      int // conversations answered from facts kept at the same line count
	summaries int // conversations answered from their saved summary
}

func (t *catalogTrace) note(loaded, kept bool) {
	if t == nil {
		return
	}
	if loaded {
		t.loaded++
	}
	if kept {
		t.kept++
	} else {
		t.computed++
	}
}

// catalogOf is the state's list facts, derived again only when lines were
// appended since. The caller holds the transcript lock or owns the state.
func (s *transcriptFileState) catalogOf(id seam.OpaqueID) (conversationFacts, error) {
	if memo := s.catalog; memo != nil && memo.lines == len(s.ordered) {
		return copyConversationFacts(memo.facts), memo.err
	}
	facts, err := factsOfState(id, s)
	s.catalog = &catalogFactsMemo{lines: len(s.ordered), facts: facts, err: err}
	return copyConversationFacts(facts), err
}

// conversationFacts reads one conversation's facts: from its parsed
// transcript when this process holds it, otherwise from its saved summary,
// which is made from the transcript when missing or out of date.
func (f *TranscriptFiles) conversationFacts(ctx context.Context, id seam.OpaqueID, trace *catalogTrace) (conversationFacts, error) {
	if err := ctx.Err(); err != nil {
		return conversationFacts{}, err
	}
	if facts, open, err := f.openFacts(id, trace); open {
		return facts, err
	}
	path, _, err := f.path(string(id))
	if err != nil {
		return conversationFacts{}, err
	}
	info, err := statTranscript(path)
	if errors.Is(err, os.ErrNotExist) {
		return conversationFacts{}, conversationRootMissing(id) // no file states no owner
	}
	if err != nil {
		return conversationFacts{}, err
	}
	sum, err := f.summaryOf(ctx, string(id), info)
	if err != nil {
		return conversationFacts{}, err
	}
	if trace != nil {
		trace.summaries++
	}
	return sum.listFacts()
}

// openFacts answers from the parsed transcript when this process holds it
// (open is false otherwise), under one transcript lock.
func (f *TranscriptFiles) openFacts(id seam.OpaqueID, trace *catalogTrace) (facts conversationFacts, open bool, err error) {
	// A conversation this process has not parsed answers from its summary
	// without a lock, so a catalog page never waits behind a cold parse.
	if f.openState(string(id)) == nil {
		return conversationFacts{}, false, nil
	}
	defer f.lockConv(string(id), "catalog_facts")()
	state := f.openState(string(id))
	if state == nil {
		return conversationFacts{}, false, nil // dropped while this waited
	}
	kept := state.catalog != nil && state.catalog.lines == len(state.ordered)
	facts, err = state.catalogOf(id)
	trace.note(false, kept)
	return facts, true, err
}

func copyConversationFacts(facts conversationFacts) conversationFacts {
	if facts.Parent != nil {
		parent := *facts.Parent
		facts.Parent = &parent
	}
	if facts.BranchHead != nil {
		branchHead := *facts.BranchHead
		facts.BranchHead = &branchHead
	}
	return facts
}

// factsOfState derives a conversation's facts from its parsed transcript: its
// owner, its current head, its title and lineage, and its last turn.
func factsOfState(id seam.OpaqueID, state *transcriptFileState) (conversationFacts, error) {
	var root ConversationRoot
	found, err := readFoldedFact(string(id), state, factRoot, &root)
	if err != nil {
		return conversationFacts{}, err
	}
	if !found {
		return conversationFacts{}, conversationRootMissing(id)
	}
	var head Head
	found, err = readFoldedFact(string(id), state, factHead, &head)
	if err != nil {
		return conversationFacts{}, err
	}
	if !found {
		return conversationFacts{}, catalogError(seam.CodeConversationMissing, "conversation_head_missing", "The exact conversation has no saved head.")
	}
	var meta ConversationMeta
	if found, err = readFoldedFact(string(id), state, factMeta, &meta); err != nil {
		return conversationFacts{}, err
	}
	if !found || meta.RootID == "" {
		meta.RootID = string(id) // no saved title or lineage: its own root, untitled
	}
	updated, messages, err := stateActivity(string(id), state)
	if err != nil {
		return conversationFacts{}, err
	}
	if updated.Before(root.CreatedAt) {
		updated = root.CreatedAt
	}
	out := conversationFacts{ConversationID: id, UpdatedAt: updated, MessageCount: messages, StandingAgentID: seam.OpaqueID(root.StandingAgentID),
		HeadID: seam.OpaqueID(head.HeadID), Generation: int(head.Generation), CreatedAt: root.CreatedAt,
		Title: meta.Title, TitleSource: meta.TitleSource, MetadataRevision: meta.Revision, Root: seam.OpaqueID(meta.RootID)}
	if meta.ParentID != "" {
		parent := seam.OpaqueID(meta.ParentID)
		out.Parent = &parent
	}
	if meta.BranchHeadID != "" {
		branchHead := seam.OpaqueID(meta.BranchHeadID)
		out.BranchHead = &branchHead
	}
	return out, nil
}
