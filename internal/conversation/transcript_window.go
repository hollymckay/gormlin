package conversation

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A conversation is read the way Claude Code reads a session: the lines at the
// head of its file, where the facts written when it was made are (root, meta,
// model choice), and the lines from the end back to the context floor, the
// newest compaction boundary and the turn it covers. Nothing in between is
// read. A conversation with no compaction boundary is in the model's context
// whole, so its window is the whole file.

const (
	// windowHeadMaxBytes bounds the forward read of a file's head; it stops
	// earlier at the first message line.
	windowHeadMaxBytes = 1 << 20
	// factContextFloor marks a saved compaction: the turns at or below its
	// generation are covered by a summary and never read back for the model.
	factContextFloor = "context_floor"
)

// transcriptParseHook, when a test sets it, runs once per window read after
// the head is read, with the caller's locks held. It is nil in production.
var transcriptParseHook func(conversationID string)

type contextFloorFact struct {
	CoveredGeneration int64     `json:"covered_generation"`
	CheckpointID      string    `json:"checkpoint_id,omitempty"`
	At                time.Time `json:"at"`
}

// readTranscriptWindow is the conversation's head lines and its lines back
// to the context floor, in file order. bytes is what was read.
func (f *TranscriptFiles) readTranscriptWindow(ctx context.Context, path, conversationID, transcriptID string) (*transcriptFileState, int64, error) {
	state := &transcriptFileState{byID: make(map[string]transcriptFileLine)}
	head, headBytes, err := readTranscriptHead(path, conversationID, transcriptID)
	if errors.Is(err, os.ErrNotExist) {
		return state, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if transcriptParseHook != nil {
		transcriptParseHook(conversationID)
	}
	var newest []transcriptFileLine
	var floor int64
	stats, err := f.scanTranscriptNewest(ctx, conversationID, transcriptID, "window", time.Time{}, func(line transcriptFileLine, newestFirst bool) bool {
		if floor > 0 && line.Kind == "message" && line.ConversationGeneration < floor {
			return false
		}
		if floor == 0 && line.Kind == factKinds {
			floor = floorOfFact(line)
		}
		newest = append(newest, line)
		return true
	})
	if errors.Is(err, os.ErrNotExist) {
		return state, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	for _, line := range head {
		state.byID[line.EntryID] = line
		state.ordered = append(state.ordered, line)
	}
	for i := len(newest) - 1; i >= 0; i-- {
		line := newest[i]
		if _, seen := state.byID[line.EntryID]; seen {
			continue
		}
		state.byID[line.EntryID] = line
		state.ordered = append(state.ordered, line)
	}
	state.tailUncertain = stats.tornTailIgnored
	return state, stats.bytes + headBytes, nil
}

// floorOfFact is the covered generation a compaction boundary fact names, or 0.
func floorOfFact(line transcriptFileLine) int64 {
	switch line.Fact {
	case factContextFloor:
		var fact contextFloorFact
		if json.Unmarshal(line.Value, &fact) == nil {
			return fact.CoveredGeneration
		}
	case factContextHandoff:
		var fact contextHandoffFact
		if json.Unmarshal(line.Value, &fact) == nil {
			return int64(fact.CoveredGeneration)
		}
	}
	return 0
}

// readTranscriptHead reads the file forward until its first message line or
// windowHeadMaxBytes: the facts a conversation states when it is made.
func readTranscriptHead(path, conversationID, transcriptID string) ([]transcriptFileLine, int64, error) {
	file, _, err := openTranscriptStream(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var lines []transcriptFileLine
	var read int64
	for read < windowHeadMaxBytes {
		raw, readErr := reader.ReadBytes('\n')
		read += int64(len(raw))
		if len(raw) > 0 && raw[len(raw)-1] == '\n' {
			if lineKind(raw) == "message" {
				break
			}
			line, decodeErr := decodeTranscriptLine(raw, -1, conversationID, transcriptID)
			if decodeErr != nil {
				logUnreadableLine(conversationID, "head", decodeErr)
			} else {
				lines = append(lines, line)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, read, readErr
		}
	}
	return lines, read, nil
}

// logUnreadableLine reports a line that is not JSON the host can read. The
// read goes on without it.
func logUnreadableLine(conversationID, where string, err error) {
	slog.Default().Warn("conversation transcript line could not be read; it is skipped", "module", string(seam.ModuleConversation),
		"conversation_id", conversationID, "where", where, "cause", err.Error())
}

// operationMessages is the user and assistant messages of one operation, read
// from the newest line back until both are found (the archived file when the
// conversation is archived).
func (f *TranscriptFiles) operationMessages(ctx context.Context, conversationID, operationID string) ([2]Message, error) {
	_, transcriptID, err := f.path(conversationID)
	if err != nil {
		return [2]Message{}, err
	}
	var pair [2]Message
	_, err = f.scanTranscriptNewest(ctx, conversationID, transcriptID, "operation_messages", time.Time{}, func(line transcriptFileLine, _ bool) bool {
		if line.Kind != "message" || line.OperationID != operationID || line.Message == nil {
			return true
		}
		switch {
		case line.Role == "assistant" && pair[1].MessageID == "":
			pair[1] = sharedMessage(line.Message)
		case line.Role == "user" && pair[0].MessageID == "":
			pair[0] = sharedMessage(line.Message)
		}
		return pair[0].MessageID == "" || pair[1].MessageID == ""
	})
	return pair, err
}

// appendContextFloor writes the compaction boundary a window read stops at.
func (f *TranscriptFiles) appendContextFloor(ctx context.Context, conversationID string, covered int64, checkpointID string) error {
	return f.AppendFact(ctx, conversationID, factContextFloor, contextFloorFact{CoveredGeneration: covered, CheckpointID: checkpointID, At: time.Now().UTC()})
}
