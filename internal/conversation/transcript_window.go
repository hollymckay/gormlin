package conversation

import (
	"bufio"
	"bytes"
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
	var floor, carried int64
	forward := false // a compressed (archived) file streams oldest first, whole
	// The scan itself stops at the context floor (transcript_reverse.go).
	stats, err := f.scanTranscriptNewest(ctx, conversationID, transcriptID, "window", time.Time{}, func(line transcriptFileLine, newestFirst bool) bool {
		if !newestFirst {
			forward = true
			newest = append(newest, line)
			return true
		}
		if line.Kind == factKinds {
			if floor == 0 {
				floor = floorOfFact(line)
			}
			if line.Fact == factStickyCarried {
				var fact stickyCarriedFact
				if json.Unmarshal(line.Value, &fact) == nil {
					carried = max(carried, fact.CoveredGeneration)
				}
			}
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
	for n := range newest {
		line := newest[len(newest)-1-n]
		if forward {
			line = newest[n]
		}
		if _, seen := state.byID[line.EntryID]; seen {
			continue
		}
		state.byID[line.EntryID] = line
		state.ordered = append(state.ordered, line)
	}
	state.tailUncertain = stats.tornTailIgnored
	if stats.stop == "context_floor" && carried < floor && len(newest) > 0 {
		// The floor was written before floors carried the sticky facts.
		state.carryFloor, state.carryBefore = floor, newest[len(newest)-1].offset
	}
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
// In a plain file the head stops at its first turn line (opensTurnState):
// the lines that close a turn follow it and the head never reads them, so an
// admission whose result, or a queued item whose settling line, lies between
// the head and the newest lines would read as still open. A compressed file
// has no tail read (readTranscriptLite), so its head keeps the turn lines
// before the first message; its readers stream the whole file and settle them.
func readTranscriptHead(path, conversationID, transcriptID string) ([]transcriptFileLine, int64, error) {
	file, compressed, err := openTranscriptStream(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	var lines []transcriptFileLine
	var read int64
	for read < windowHeadMaxBytes {
		raw, readErr := reader.ReadBytes('\n')
		start := read
		read += int64(len(raw))
		if len(raw) > 0 && raw[len(raw)-1] == '\n' {
			if kind := lineKind(raw); kind == "message" || !compressed && kind != factKinds {
				break
			}
			line, decodeErr := decodeTranscriptLine(raw, -int(start)-1, conversationID, transcriptID)
			if decodeErr != nil {
				logUnreadableLine(conversationID, "head", decodeErr)
			} else if !compressed && opensTurnState(line) {
				break
			} else {
				line.offset = start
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

// opensTurnState reports a fact line that summaryFold folds as open state
// only a later line can settle: a queued inbox item or a policy hold.
// Admissions, results and messages stop the head before decoding.
func opensTurnState(line transcriptFileLine) bool {
	return line.Fact == factInboxQueue || line.Fact == factPolicyHold
}

// liteTailBytes is how much of a file's end readTranscriptLite reads first;
// it reads more only when no whole line fits, up to liteTailMaxBytes.
const (
	liteTailBytes    = 256 << 10
	liteTailMaxBytes = 32 << 20
)

// readTranscriptLite is the file's head lines and its newest lines, the way
// Claude Code's readHeadAndTail reads a session for its list. A compressed
// (archived) file gives its head only.
func readTranscriptLite(path, conversationID, transcriptID string) (*transcriptFileState, error) {
	head, _, err := readTranscriptHead(path, conversationID, transcriptID)
	if err != nil {
		return nil, err
	}
	tail, torn, err := readTranscriptTail(path, conversationID)
	if err != nil {
		return nil, err
	}
	state := &transcriptFileState{byID: make(map[string]transcriptFileLine), tailUncertain: torn}
	for _, lines := range [][]transcriptFileLine{head, tail} {
		for _, line := range lines {
			if _, seen := state.byID[line.EntryID]; seen {
				continue
			}
			state.byID[line.EntryID] = line
			state.ordered = append(state.ordered, line)
		}
	}
	return state, nil
}

// readTranscriptTail is the whole lines in the last liteTailBytes of a plain
// transcript file (more when no whole line fits). torn says the file ends in
// an incomplete line, which is left out.
func readTranscriptTail(path, conversationID string) ([]transcriptFileLine, bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	size := info.Size()
	for want := int64(liteTailBytes); want <= liteTailMaxBytes; want *= 4 {
		start := size - want
		if start < 0 {
			start = 0
		}
		buf := make([]byte, size-start)
		if _, err := file.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		torn := len(buf) > 0 && buf[len(buf)-1] != '\n'
		if torn {
			buf = buf[:bytes.LastIndexByte(buf, '\n')+1]
		}
		if start > 0 {
			first := bytes.IndexByte(buf, '\n')
			if first < 0 || first == len(buf)-1 {
				continue // no whole line yet
			}
			buf = buf[first+1:]
		}
		var lines []transcriptFileLine
		for len(buf) > 0 {
			end := bytes.IndexByte(buf, '\n')
			line, err := decodeTranscriptLine(buf[:end+1], -1, conversationID, "")
			if err != nil {
				logUnreadableLine(conversationID, "tail", err)
			} else {
				lines = append(lines, line)
			}
			buf = buf[end+1:]
		}
		return lines, torn, nil
	}
	return nil, false, nil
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

// appendContextFloor writes the compaction boundary a window read stops at,
// and carries the sticky facts past it (transcript_sticky_facts.go).
func (f *TranscriptFiles) appendContextFloor(ctx context.Context, conversationID string, covered int64, checkpointID string) error {
	if err := f.AppendFact(ctx, conversationID, factContextFloor, contextFloorFact{CoveredGeneration: covered, CheckpointID: checkpointID, At: time.Now().UTC()}); err != nil {
		return err
	}
	return f.carryStickyFacts(ctx, conversationID, covered)
}
