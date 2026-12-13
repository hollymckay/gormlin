package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (f *TranscriptFiles) appendLine(conversationID string, line transcriptFileLine) (TranscriptFileRef, error) {
	return f.appendLineContext(context.Background(), conversationID, line)
}

func (f *TranscriptFiles) appendLineContext(ctx context.Context, conversationID string, line transcriptFileLine) (TranscriptFileRef, error) {
	ref, err := f.appendLineDurable(conversationID, line)
	if err == nil {
		notifyActivityContext(ctx, conversationID)
	}
	return ref, err
}

// appendLineDurable appends the line without publishing state signals. A write
// that failed leaves the file as it was, so the caller's retry is a plain new
// append; a Sync that failed after the write succeeded is retried in the
// background (writeTranscriptBytes) and is not an error here.
func (f *TranscriptFiles) appendLineDurable(conversationID string, line transcriptFileLine) (TranscriptFileRef, error) {
	ref, err := f.appendLineLocked(conversationID, line)
	return ref, err
}

// appendLineLocked writes one line at the end of the conversation's file, the
// way Claude Code appends to a session: the file is not read first and the
// line is not checked against the lines before it. A read window the cache
// holds gets the line too.
func (f *TranscriptFiles) appendLineLocked(conversationID string, line transcriptFileLine) (TranscriptFileRef, error) {
	defer f.lockConv(conversationID, "append")()
	return f.appendLineHeld(conversationID, line, nil)
}

// appendLineHeld is appendLineLocked for a caller that holds the
// conversation's lock. The line also goes into state, or into the cached read
// window when state is nil.
func (f *TranscriptFiles) appendLineHeld(conversationID string, line transcriptFileLine, state *transcriptFileState) (TranscriptFileRef, error) {
	path, transcriptID, err := f.path(conversationID)
	if err != nil {
		return TranscriptFileRef{}, err
	}
	line.Version, line.TranscriptID, line.ConversationID = transcriptFileVersion, transcriptID, conversationID
	if err := validateTranscriptLine(line, conversationID, transcriptID); err != nil {
		return TranscriptFileRef{}, err
	}
	if err := repairTornTranscriptTail(path); err != nil {
		return TranscriptFileRef{}, err
	}
	data, err := json.Marshal(line)
	if err != nil {
		return TranscriptFileRef{}, fmt.Errorf("encode conversation transcript entry: %w", err)
	}
	// Cache the bytes we own, never caller-owned nested slices or pointers.
	var retained transcriptFileLine
	if err := json.Unmarshal(data, &retained); err != nil {
		return TranscriptFileRef{}, err
	}
	// The command index learns the line before its bytes exist, so no line on
	// disk is missing from it (work_command_index.go).
	indexed := noteWorkCommandLine(f, conversationID, line)
	if state == nil {
		state = f.openState(conversationID)
	}
	at, err := f.writeTranscriptBytes(conversationID, path, line.EntryID, append(data, '\n'))
	if err != nil {
		if state != nil {
			state.tailUncertain = true
		}
		if indexed != "" {
			slog.Default().Warn("work command index keeps a command whose line was not written", "module", string(seam.ModuleConversation),
				"conversation_id", conversationID, "entry_id", line.EntryID, "command_id", indexed, "cause", err.Error(),
				"effect", "a lookup of the command reads this transcript, finds no line and logs it")
		}
		return TranscriptFileRef{}, &TranscriptAppendError{conversationID, line.EntryID, false, err}
	}
	retained.offset = at
	if state != nil {
		state.byID[line.EntryID] = retained
		state.ordered = append(state.ordered, retained)
		f.noteAppendedLocked(conversationID, path, state)
	}
	return transcriptRef(line), nil
}

// transcriptRef addresses a cached line.
func transcriptRef(line transcriptFileLine) TranscriptFileRef {
	return TranscriptFileRef{TranscriptID: line.TranscriptID, EntryID: line.EntryID}
}
func repairTornTranscriptTail(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open conversation transcript for recovery: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	const blockSize = 32 * 1024
	position := info.Size()
	buffer := make([]byte, blockSize)
	for position > 0 {
		start := position - blockSize
		if start < 0 {
			start = 0
		}
		chunk := buffer[:position-start]
		if _, err := file.ReadAt(chunk, start); err != nil {
			return err
		}
		if index := bytes.LastIndexByte(chunk, '\n'); index >= 0 {
			if err := file.Truncate(start + int64(index+1)); err != nil {
				return fmt.Errorf("truncate torn conversation transcript tail: %w", err)
			}
			return file.Sync()
		}
		position = start
	}
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("truncate torn conversation transcript file: %w", err)
	}
	return file.Sync()
}
