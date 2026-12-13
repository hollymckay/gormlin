package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// AppendCopiedMessages writes a new conversation's copied history (Branch)
// with one open, one write and one Sync for the whole set, instead of a
// synced append per message. Each line is validated and keyed exactly like
// AppendMessage (conversation/generation/role); a retry that finds an
// identical line reuses it. The messages carry no operation: they were
// committed by the source conversation, not by a turn of this one.
func (f *TranscriptFiles) AppendCopiedMessages(ctx context.Context, conversationID string, messages []Message) ([]TranscriptFileRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	defer f.lockConv(conversationID, "append_copied")()
	state, path, transcriptID, err := f.state(conversationID)
	if err != nil {
		return nil, err
	}
	refs := make([]TranscriptFileRef, len(messages))
	pending := make([]transcriptFileLine, 0, len(messages))
	pendingIndex := make([]int, 0, len(messages))
	sizes := make([]int64, 0, len(messages))
	var body []byte
	for i, message := range messages {
		if message.ConversationID != conversationID || message.MessageID == "" || (message.Role != "user" && message.Role != "assistant") {
			return nil, errors.New("copied transcript message identity is incomplete")
		}
		entry := TranscriptFileMessage{
			MessageID: message.MessageID, ConversationID: conversationID, Generation: message.Generation,
			Role: message.Role, Outcome: message.Outcome, CreatedAt: message.CreatedAt.UTC(),
			Content: append(json.RawMessage(nil), message.Content...), InboxItems: append([]seam.InboxItem(nil), message.InboxItems...),
			AcceptedAt: message.AcceptedAt, WorkingTurns: message.WorkingTurns, Provenance: message.Provenance,
			AgentDefinition: message.AgentDefinition, FinalAssistantReport: message.FinalAssistantReport,
			SentKeyframe: message.SentKeyframe, HostPromptAppends: append([]seam.HostPromptAppend(nil), message.HostPromptAppends...),
		}
		line := transcriptFileLine{Version: transcriptFileVersion, EntryID: messageEntryID(conversationID, message.Generation, message.Role),
			Kind: "message", ConversationID: conversationID, TranscriptID: transcriptID, ConversationGeneration: message.Generation,
			Role: message.Role, At: message.CreatedAt.UTC(), Message: &entry}
		if err := validateTranscriptLine(line, conversationID, transcriptID); err != nil {
			return nil, fmt.Errorf("copied transcript message %s: %w", message.MessageID, err)
		}
		if prior, exists := state.byID[line.EntryID]; exists {
			if !sameTranscriptLine(prior, line) {
				return nil, fmt.Errorf("copied transcript entry %s conflicts with retained history", line.EntryID)
			}
			refs[i] = transcriptRef(prior)
			continue
		}
		data, err := json.Marshal(line)
		if err != nil {
			return nil, fmt.Errorf("encode copied transcript entry: %w", err)
		}
		var retained transcriptFileLine
		if err := json.Unmarshal(data, &retained); err != nil {
			return nil, err
		}
		body = append(append(body, data...), '\n')
		sizes = append(sizes, int64(len(data))+1)
		pending = append(pending, retained)
		pendingIndex = append(pendingIndex, i)
	}
	if len(pending) == 0 {
		return refs, nil
	}
	if err := repairTornTranscriptTail(path); err != nil {
		return nil, err
	}
	at, err := f.writeTranscriptBytes(conversationID, path, pending[0].EntryID, body)
	if err != nil {
		state.tailUncertain = true
		return nil, fmt.Errorf("append copied conversation history: %w", err)
	}
	for n, line := range pending {
		if at >= 0 {
			line.offset = at
			at += sizes[n]
		}
		state.byID[line.EntryID] = line
		state.ordered = append(state.ordered, line)
		refs[pendingIndex[n]] = transcriptRef(line)
	}
	f.noteAppendedLocked(conversationID, path, state)
	return refs, nil
}
