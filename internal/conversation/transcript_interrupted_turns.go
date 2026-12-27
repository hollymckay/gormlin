package conversation

import (
	"encoding/json"
	"log/slog"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// interruptedTurnMarker closes, for the model, a turn Gormlin stopped in
// before it replied. Stop must never mean forget what was said: the person's
// message stays in the history, answered by this marker, so their next
// message arrives as its own turn.
const interruptedTurnMarker = "[Gormlin stopped while this turn was running, before I replied. The message above was " +
	"received; nothing I did in this turn was saved. The next message says what to do now.]"

// interruptedReplyMarker follows the part of a reply the transcript holds for
// a turn Gormlin stopped in.
const interruptedReplyMarker = "[Gormlin stopped during this turn; the reply above is what was saved of it.]"

// interruptedTurn is one turn the read window holds no committed messages
// for although it was taken: its admission line and the message pair the
// model reads in its place.
type interruptedTurn struct {
	index int // the admission's line in the window
	pair  [2]transcriptFileLine
}

// interruptedTurns are the window's turns that were cut off: an admission
// line with no result line that this process did not admit (an earlier
// process stopped during it, cutOffAdmission), or an interrupted result line
// with no committed pair (the policy hold rebuild's, or an earlier version's
// boot sweep). The window's lines after its head run to the end of the file,
// so a missing result line is missing from the file.
func interruptedTurns(conversationID string, state *transcriptFileState, fold *committedFold) []interruptedTurn {
	summary := state.summaryOf()
	var out []interruptedTurn
	taken := map[string]bool{}
	for index, line := range state.ordered {
		switch {
		case line.Kind == "admission" && cutOffAdmission(line, index, summary, true):
		case line.Kind == "result" && fold.pairByOp[line.OperationID] == 0 && interruptedOutcome(line):
			admission, found := summary.admissionLine[line.OperationID]
			if !found {
				continue // its admission is older than the window
			}
			index, line = admission, state.ordered[admission]
		default:
			continue
		}
		if taken[line.OperationID] {
			continue
		}
		taken[line.OperationID] = true
		pair, ok := interruptedPair(conversationID, line, fold.bodies.assistants[line.OperationID])
		if !ok {
			continue
		}
		out = append(out, interruptedTurn{index: index, pair: pair})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].index < out[j].index })
	return out
}

func interruptedOutcome(result transcriptFileLine) bool {
	var r struct {
		Outcome seam.Outcome `json:"outcome"`
	}
	return json.Unmarshal(result.Result, &r) == nil && r.Outcome == seam.OutcomeInterrupted
}

// interruptedPair is the user message the admission accepted and what answers
// it: the newest reply body the transcript holds for the turn followed by a
// marker (the process stopped between writing it and the result line), else
// the marker alone. Message lines are written when a turn commits, so a turn
// cut off while it ran has no reply body. The pair is at the generation its
// turn would have committed at, one past the head it was admitted on: a saved
// summary covers at most the head it was made at, so one made before the turn
// never covers it.
func interruptedPair(conversationID string, admission transcriptFileLine, replies []transcriptFileLine) ([2]transcriptFileLine, bool) {
	var accepted seam.Accepted
	if err := json.Unmarshal(admission.Accepted, &accepted); err != nil {
		slog.Default().Warn("conversation interrupted turn left out of the history", "module", string(seam.ModuleConversation),
			"conversation_id", conversationID, "operation_id", admission.OperationID, "cause", err.Error(),
			"effect", "the model does not see this turn's message; its admission line could not be read")
		return [2]transcriptFileLine{}, false
	}
	if accepted.Input == nil && len(accepted.InboxItems) == 0 {
		return [2]transcriptFileLine{}, false // nothing was said
	}
	input, err := encodeContent(accepted.Input)
	if err != nil {
		return [2]transcriptFileLine{}, false
	}
	marker := seam.TextContent(interruptedTurnMarker)
	if len(replies) > 0 {
		if saved, decodeErr := decodeContent(sharedMessage(replies[len(replies)-1].Message)); decodeErr == nil && len(saved.Blocks) > 0 {
			saved.Blocks = append(saved.Blocks, seam.TextContent(interruptedReplyMarker).Blocks...)
			marker = saved
		}
	}
	reply, err := encodeContent(&marker)
	if err != nil {
		return [2]transcriptFileLine{}, false
	}
	at, generation, op := admission.At, admission.ConversationGeneration+1, admission.OperationID
	userID := string(accepted.MessageID)
	if userID == "" {
		userID = digestID(op + "\x00interrupted_input")
	}
	user := &TranscriptFileMessage{MessageID: userID, ConversationID: conversationID, Generation: generation, Role: "user",
		OperationID: op, CreatedAt: at, Content: input, InboxItems: accepted.InboxItems, Provenance: accepted.Provenance, AgentDefinition: accepted.AgentDefinition}
	assistant := &TranscriptFileMessage{MessageID: digestID(op + "\x00interrupted_reply"), ConversationID: conversationID,
		Generation: generation, Role: "assistant", OperationID: op, Outcome: seam.OutcomeInterrupted, CreatedAt: at, Content: reply}
	line := func(m *TranscriptFileMessage) transcriptFileLine {
		return transcriptFileLine{EntryID: digestID(op + "\x00interrupted\x00" + m.Role), Kind: "message", ConversationID: conversationID,
			ConversationGeneration: generation, OperationID: op, Role: m.Role, At: at, Message: m}
	}
	return [2]transcriptFileLine{line(user), line(assistant)}, true
}

// withInterruptedTurns is the committed lines with each interrupted turn's
// pair in its place: before the first pair published after its admission.
func withInterruptedTurns(lines []transcriptFileLine, pairLines []int, turns []interruptedTurn) []transcriptFileLine {
	if len(turns) == 0 || len(lines) != 2*len(pairLines) {
		return lines
	}
	out := make([]transcriptFileLine, 0, len(lines)+2*len(turns))
	next := 0
	for i, published := range pairLines {
		for ; next < len(turns) && turns[next].index < published; next++ {
			out = append(out, turns[next].pair[0], turns[next].pair[1])
		}
		out = append(out, lines[2*i], lines[2*i+1])
	}
	for ; next < len(turns); next++ {
		out = append(out, turns[next].pair[0], turns[next].pair[1])
	}
	return out
}
