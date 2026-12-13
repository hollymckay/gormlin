package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A conversation's own facts (who owns it, its title, its head) are "fact"
// lines in its transcript file. The last line for a fact name wins; the
// in-process view is rebuilt from the file when the transcript is first read.
const (
	factRoot  = "root" // ConversationRoot
	factMeta  = "meta" // ConversationMeta: title, title source and revision, lineage
	factHead  = "head" // Head
	factKinds = "fact"
)

// ConversationRoot is the first fact of every conversation.
type ConversationRoot struct {
	StandingAgentID string    `json:"standing_agent_id"`
	CreatedAt       time.Time `json:"created_at"`
	// AdmissionCoverageVersion 1 means this conversation was created by a
	// writer that durably records every accepted dispatch before its effect.
	AdmissionCoverageVersion int `json:"admission_coverage_version,omitempty"`
	// Grant coverage identifies writers that marked delegation at initial publication.
	OperatorGrantCoverage int                         `json:"operator_grant_coverage,omitempty"`
	ChildAuthority        *conversationChildAuthority `json:"child_operator_authority,omitempty"`
	RolloverPredecessor   seam.OpaqueID               `json:"grant_rollover_predecessor,omitempty"`
}

// ConversationMeta is the title and lineage of a conversation.
type ConversationMeta struct {
	Title        string `json:"title"`
	TitleSource  string `json:"title_source"`
	Revision     int64  `json:"revision"`
	RootID       string `json:"root_conversation_id,omitempty"`
	ParentID     string `json:"parent_conversation_id,omitempty"`
	BranchHeadID string `json:"branch_head_id,omitempty"`
}

// AppendFact appends one conversation fact line. It is durable when it returns.
func (f *TranscriptFiles) AppendFact(ctx context.Context, conversationID, name string, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode conversation fact %q: %w", name, err)
	}
	_, err = f.appendLineDurable(conversationID, transcriptFileLine{EntryID: newUUID(), Kind: factKinds, Fact: name,
		At: time.Now().UTC(), Value: raw})
	if err != nil {
		recordRolloverSetupFactFailure(ctx, conversationID, name, raw, err)
		return fmt.Errorf("append conversation fact %q for %s: %w", name, conversationID, err)
	}
	notifyActivityContext(ctx, conversationID)
	slog.Default().Debug("conversation fact appended", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "fact", name, "bytes", len(raw))
	return nil
}

// ReadFact decodes the last line of a fact in the conversation's read window
// (transcript_window.go) into out. found is false when the window has no
// such fact.
func (f *TranscriptFiles) ReadFact(ctx context.Context, conversationID, name string, out any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	defer f.lockConv(conversationID, "read_fact")()
	state, _, _, err := f.state(conversationID)
	if err != nil {
		return false, err
	}
	return readStateFact(conversationID, state, name, out)
}

// readStateFact is ReadFact over a parsed transcript; the caller holds the
// transcript lock. The head is the last head of the kept projection.
func readStateFact(conversationID string, state *transcriptFileState, name string, out any) (bool, error) {
	if name == factHead {
		projection := state.committedOf(conversationID)
		if projection.err != nil {
			return false, projection.err
		}
		heads := projection.p.heads
		if len(heads) == 0 {
			return false, nil
		}
		raw, err := json.Marshal(heads[len(heads)-1])
		if err != nil {
			return false, err
		}
		return true, json.Unmarshal(raw, out)
	}
	last := -1
	for i := len(state.ordered) - 1; i >= 0 && last < 0; i-- {
		if line := state.ordered[i]; line.Kind == factKinds && line.Fact == name {
			last = i
		}
	}
	return readStateFactAt(conversationID, state, name, last, out)
}

// readFoldedFact is readStateFact finding the fact's last line from the
// state's summary fold instead of scanning back through every line.
func readFoldedFact(conversationID string, state *transcriptFileState, name string, out any) (bool, error) {
	if name == factHead {
		return readStateFact(conversationID, state, name, out)
	}
	last, ok := state.summaryOf().lastFact[name]
	if !ok {
		last = -1
	}
	return readStateFactAt(conversationID, state, name, last, out)
}

// readStateFactAt decodes the fact line at index last, or reads the fact
// from the file's result lines when it has no line of that name (last < 0).
func readStateFactAt(conversationID string, state *transcriptFileState, name string, last int, out any) (bool, error) {
	if last >= 0 {
		if err := json.Unmarshal(state.ordered[last].Value, out); err != nil {
			return false, fmt.Errorf("decode conversation fact %q for %s: %w", name, conversationID, err)
		}
		return true, nil
	}
	if raw, ok := factFromLines(conversationID, state.ordered, name); ok {
		if err := json.Unmarshal(raw, out); err != nil {
			return false, fmt.Errorf("decode conversation fact %q for %s from its result lines: %w", name, conversationID, err)
		}
		return true, nil
	}
	return false, nil
}

// Messages returns the committed messages in causal order (generation, user
// before assistant), exactly as their lines were written.
func (f *TranscriptFiles) Messages(ctx context.Context, conversationID string) ([]Message, error) {
	_, messages, err := f.committedSnapshot(ctx, conversationID)
	return messages, err
}

// transcriptHead is the conversation's current head: the last head fact.
func transcriptHead(ctx context.Context, files *TranscriptFiles, conversationID string) (Head, error) {
	if files == nil {
		return Head{}, errors.New("conversation transcript files are not open")
	}
	var head Head
	found, err := files.ReadFact(ctx, conversationID, factHead, &head)
	if err != nil {
		return Head{}, err
	}
	if !found {
		return Head{}, &NotFoundError{ConversationID: conversationID}
	}
	return head, nil
}

// settledFileSet is the transcript files used by functions that no longer
// receive homes; the Store registers its files when it opens them.
func settledFiles(files ...*TranscriptFiles) (*TranscriptFiles, error) {
	for _, f := range files {
		if f != nil {
			return f, nil
		}
	}
	if f := defaultTranscriptFiles(); f != nil {
		return f, nil
	}
	return nil, errors.New("conversation transcript files are not open: call EnableTranscriptFiles or homes.UseHomes first")
}
