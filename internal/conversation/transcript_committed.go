package conversation

import (
	"context"
	"encoding/json"
)

// This is a projection of the transcript, never another durable authority.
// Bodies are prepared lines. A matching result commits them. Historical copied
// histories (including rollover bootstrap) instead carry an exact head fact.
type committedTranscript struct {
	lines   []transcriptFileLine
	heads   []Head
	entries map[string]bool
}

// Index only preceding body lines so a later append cannot retroactively make
// an earlier terminal result commit a different input.
type transcriptBodyIndex struct {
	assistants  map[string][]transcriptFileLine
	users       map[int64][]transcriptFileLine
	byMessageID map[string][]transcriptFileLine
}

type commitCoordinates struct {
	ConversationID string `json:"conversation_id"`
	OperationID    string `json:"operation_id"`
	HeadID         string `json:"conversation_head_id"`
	Generation     *int64 `json:"conversation_generation"`
	MessageID      string `json:"message_id"`
}

// projectCommitted projects every line at once (transcript_committed_fold.go).
func projectCommitted(conversationID string, lines []transcriptFileLine) (committedTranscript, error) {
	fold := newCommittedFold(conversationID)
	for _, line := range lines {
		fold.add(line)
	}
	return fold.p, nil
}

func (p committedTranscript) generation() int64 {
	if len(p.heads) == 0 {
		return 0
	}
	return p.heads[len(p.heads)-1].Generation
}

// resultPair is the user and assistant messages a result commits: the newest
// assistant line of its operation (at its generation when the result names
// one) and the user line of that generation.
func resultPair(bodies transcriptBodyIndex, result transcriptFileLine, r commitCoordinates) ([2]transcriptFileLine, bool) {
	candidates := bodies.assistants[result.OperationID]
	for i := len(candidates) - 1; i >= 0; i-- {
		b := candidates[i]
		if b.Role != "assistant" || (r.Generation != nil && b.ConversationGeneration != *r.Generation) {
			continue
		}
		return pairForAssistant(bodies, b)
	}
	return [2]transcriptFileLine{}, false
}

func headPair(bodies transcriptBodyIndex, head Head) ([2]transcriptFileLine, bool) {
	candidates := bodies.byMessageID[head.MessageID]
	for i := len(candidates) - 1; i >= 0; i-- {
		b := candidates[i]
		if b.Role == "assistant" && b.ConversationGeneration == head.Generation {
			return pairForAssistant(bodies, b)
		}
	}
	return [2]transcriptFileLine{}, false
}

// pairForAssistant pairs an assistant line with the user line of its
// generation: the newest one of the same operation, else the newest one.
func pairForAssistant(bodies transcriptBodyIndex, assistant transcriptFileLine) ([2]transcriptFileLine, bool) {
	users := bodies.users[assistant.ConversationGeneration]
	var fallback *transcriptFileLine
	for i := len(users) - 1; i >= 0; i-- {
		b := users[i]
		if b.Role != "user" {
			continue
		}
		if b.OperationID == assistant.OperationID {
			return [2]transcriptFileLine{b, assistant}, true
		}
		if fallback == nil {
			fallback = &users[i]
		}
	}
	if fallback != nil {
		return [2]transcriptFileLine{*fallback, assistant}, true
	}
	return [2]transcriptFileLine{{}, assistant}, false
}

// committedSnapshot is the committed head and messages, each message a copy
// the caller owns and may change.
func (f *TranscriptFiles) committedSnapshot(ctx context.Context, conversationID string) (Head, []Message, error) {
	return f.committedMessages(ctx, conversationID, true, "committed_snapshot")
}

// committedView is committedSnapshot for a reader that only reads: its
// messages share their content, inbox items and other parts with the parsed
// transcript, which only ever appends lines, so nothing is copied. The caller
// must not change any part of them. The hydrate reply uses it: it encodes the
// messages and drops them.
func (f *TranscriptFiles) committedView(ctx context.Context, conversationID string) (Head, []Message, error) {
	return f.committedMessages(ctx, conversationID, false, "hydrate")
}

// committedViewFor is committedView for a reader that is not an open chat; site
// names it in the parse log (transcript_parse_log.go).
func (f *TranscriptFiles) committedViewFor(ctx context.Context, conversationID, site string) (Head, []Message, error) {
	return f.committedMessages(ctx, conversationID, false, site)
}

func (f *TranscriptFiles) committedMessages(ctx context.Context, conversationID string, detach bool, site string) (Head, []Message, error) {
	head, messages, _, err := f.committedMessagesAfter(ctx, conversationID, detach, site, 0)
	return head, messages, err
}

// committedMessagesAfter is committedMessages without the messages a saved
// summary covers: floor > 0 keeps the generations above it plus the newest
// generation at or below it (keptFloorGeneration), and copies only those, so
// the conversation lock is held for the turns a request uses, not for a copy
// of the whole transcript. total is the number of committed messages.
func (f *TranscriptFiles) committedMessagesAfter(ctx context.Context, conversationID string, detach bool, site string, floor int64) (Head, []Message, int, error) {
	if err := ctx.Err(); err != nil {
		return Head{}, nil, 0, err
	}
	return f.legacyCommittedMessagesAfter(ctx, conversationID, detach, site, floor, 0, "")
}

func (f *TranscriptFiles) legacyCommittedMessagesAfter(ctx context.Context, conversationID string, detach bool, site string, floor, through int64, headID string) (Head, []Message, int, error) {
	defer f.lockConv(conversationID, site)()
	state, _, _, err := f.state(conversationID)
	if err != nil {
		return Head{}, nil, 0, err
	}
	fold := state.committedOf(conversationID)
	if fold.err != nil {
		return Head{}, nil, 0, fold.err
	}
	p := fold.p
	if len(p.heads) == 0 {
		return Head{}, nil, 0, &NotFoundError{ConversationID: conversationID}
	}

	var messages []Message // nil, not empty, for a conversation with no messages
	keep := keptFloorGeneration(p.lines, floor)
	if len(p.lines) > 0 {
		messages = make([]Message, 0, keptLineCount(p.lines, floor, keep))
	}
	for _, line := range p.lines {
		if floor > 0 && line.Message.Generation <= floor && line.Message.Generation != keep {
			continue
		}
		if through > 0 && line.Message.Generation > through {
			break
		}
		if !detach {
			messages = append(messages, sharedMessage(line.Message))
			continue
		}
		m, err := detachedMessage(line.Message)
		if err != nil {
			return Head{}, nil, 0, err
		}
		messages = append(messages, m)
	}
	return p.heads[len(p.heads)-1], messages, len(p.lines), nil
}

func detachedMessage(m *TranscriptFileMessage) (Message, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return Message{}, err
	}
	var copy TranscriptFileMessage
	if err := json.Unmarshal(raw, &copy); err != nil {
		return Message{}, err
	}
	return sharedMessage(&copy), nil
}

// sharedMessage is the message of a transcript line with its parts shared.
func sharedMessage(m *TranscriptFileMessage) Message {
	return Message{MessageID: m.MessageID, ConversationID: m.ConversationID, Generation: m.Generation,
		Role: m.Role, OperationID: m.OperationID, Outcome: m.Outcome, CreatedAt: m.CreatedAt,
		Content: m.Content, InboxItems: m.InboxItems, AcceptedAt: m.AcceptedAt,
		WorkingTurns: m.WorkingTurns, Provenance: m.Provenance, AgentDefinition: m.AgentDefinition,
		FinalAssistantReport: m.FinalAssistantReport, SentKeyframe: m.SentKeyframe, HostPromptAppends: m.HostPromptAppends}
}
