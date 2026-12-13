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

// History pages are read from the end of the transcript backward, a chunk at
// a time, the way the read window is (transcript_window.go): never the whole
// file. A page's older cursor is the byte offset of the line that published
// its oldest group, and the next page reads the lines before that offset. The
// file is only appended to, so an offset stays good for as long as the file
// exists.

// historyChunkBytes is how much of the file one backward step reads.
const historyChunkBytes = 1 << 20

// historyChunk is what a backward read collected.
type historyChunk struct {
	state   *transcriptFileState // the lines read, in file order
	atStart bool                 // the read reached the file's first line
	size    int64                // the file's size (decompressed bytes read, for a compressed file)
	read    int64                // bytes read
	lines   int                  // lines decoded
}

// readHistoryChunk reads the lines that start before `before` (the whole file
// when before is 0), newest first, historyChunkBytes at a time. After each
// step enough is asked with the lines read so far in file order; the read
// stops when it says so or at the file's first line. A compressed (archived)
// transcript cannot be read from its end; it is read forward once and keeps
// the lines before `before`. A transcript with no file gives an empty chunk.
func (f *TranscriptFiles) readHistoryChunk(ctx context.Context, conversationID string, before int64, enough func(chunk historyChunk) bool) (historyChunk, error) {
	out := historyChunk{state: newWindowState(nil)}
	path, transcriptID, err := f.path(conversationID)
	if err != nil {
		return out, err
	}
	stream, compressed, err := openTranscriptScanStream(path)
	if errors.Is(err, os.ErrNotExist) {
		out.atStart = true
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer stream.Close()
	if compressed {
		return readHistoryForward(ctx, stream, conversationID, transcriptID, before)
	}
	file := stream.(*os.File)
	info, err := file.Stat()
	if err != nil {
		return out, err
	}
	out.size = info.Size()
	end := out.size
	if before > 0 && before < end {
		end = before
	}
	var newest []transcriptFileLine // newest first
	var carry []byte                // the start of a line whose beginning is in an older chunk
	trimTorn := before <= 0 || before >= out.size
	for cursor := end; cursor > 0; {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		start := max(cursor-historyChunkBytes, 0)
		buf := make([]byte, cursor-start)
		n, readErr := file.ReadAt(buf, start)
		out.read += int64(n)
		if readErr = transcriptReadAtError(n, len(buf), readErr); readErr != nil {
			return out, readErr
		}
		cursor = start
		if trimTorn {
			// The file's last line is not whole until its newline is written.
			last := bytes.LastIndexByte(buf, '\n')
			if last < 0 {
				continue
			}
			buf, trimTorn = buf[:last+1], false
		}
		data := append(buf, carry...)
		carry = nil
		for e := len(data); e > 0; {
			i := bytes.LastIndexByte(data[:e-1], '\n')
			if i < 0 && start > 0 {
				carry = append([]byte(nil), data[:e]...)
				break
			}
			raw := data[i+1 : e]
			e = i + 1
			if len(bytes.TrimSpace(raw)) == 0 {
				continue
			}
			line, decodeErr := decodeTranscriptLine(raw, -int(start+int64(i+1))-1, conversationID, transcriptID)
			if decodeErr != nil {
				logUnreadableLine(conversationID, "history", decodeErr)
				continue
			}
			line.offset = start + int64(i+1)
			newest = append(newest, line)
			out.lines++
		}
		out.atStart = cursor == 0
		out.state = newWindowState(newest)
		if enough(out) {
			break
		}
	}
	if end == 0 {
		out.atStart = true
	}
	return out, nil
}

// readHistoryForward is readHistoryChunk for a compressed transcript.
func readHistoryForward(ctx context.Context, stream io.Reader, conversationID, transcriptID string, before int64) (historyChunk, error) {
	out := historyChunk{atStart: true}
	reader := bufio.NewReaderSize(stream, 1<<20)
	var lines []transcriptFileLine
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		raw, readErr := reader.ReadBytes('\n')
		start := offset
		offset += int64(len(raw))
		out.read += int64(len(raw))
		if before > 0 && start >= before {
			break
		}
		if len(raw) > 0 && raw[len(raw)-1] == '\n' && len(bytes.TrimSpace(raw)) > 0 {
			line, err := decodeTranscriptLine(raw, -int(start)-1, conversationID, transcriptID)
			if err != nil {
				logUnreadableLine(conversationID, "history", err)
			} else {
				line.offset = start
				lines = append(lines, line)
				out.lines++
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return out, readErr
		}
	}
	out.size = offset
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	out.state = newWindowState(lines)
	return out, nil
}

// newWindowState is a transcript state of lines given newest first.
func newWindowState(newest []transcriptFileLine) *transcriptFileState {
	state := &transcriptFileState{byID: make(map[string]transcriptFileLine, len(newest)), ordered: make([]transcriptFileLine, 0, len(newest))}
	for n := len(newest) - 1; n >= 0; n-- {
		line := newest[n]
		if _, seen := state.byID[line.EntryID]; seen {
			continue
		}
		state.byID[line.EntryID] = line
		state.ordered = append(state.ordered, line)
	}
	return state
}

// historyGroupsOf selects up to limit groups published before line
// beforeLine (1-based, exclusive) of a chunk's state, oldest first.
func historyGroupsOf(ctx context.Context, conversationID string, state *transcriptFileState, beforeLine, limit int) ([]historyGroup, error) {
	state.committed, state.summary = nil, nil
	return selectHistoryGroups(ctx, state.ordered, state.committedOf(conversationID), state.summaryOf(), beforeLine, limit)
}

// readHistoryPage reads the groups of one page: up to limit groups published
// before the byte offset before (the newest when before is 0). It reads back
// until it has one group more than the page, or historySelectBytes and a whole
// group, or the file start. older is the next page's cursor, 0 when nothing
// is older.
func (f *TranscriptFiles) readHistoryPage(ctx context.Context, conversationID string, before int64, limit int) ([]historyGroup, int64, historyReadStats, error) {
	began := time.Now()
	var groups []historyGroup
	var selectErr error
	chunk, err := f.readHistoryChunk(ctx, conversationID, before, func(chunk historyChunk) bool {
		groups, selectErr = historyGroupsOf(ctx, conversationID, chunk.state, len(chunk.state.ordered)+1, limit+1)
		return selectErr != nil || len(groups) > limit || chunk.read >= historySelectBytes && len(wholeGroups(groups, chunk.atStart)) > 0
	})
	stats := historyReadStats{source: "chunk", fileBytes: chunk.size, decodedLines: chunk.lines, decodedBytes: chunk.read}
	if err == nil {
		err = selectErr
	}
	if err != nil {
		return nil, 0, stats, err
	}
	// The group past the page only says an older page exists; a group whose
	// messages begin before the chunk is read whole by the next page.
	var older int64
	if len(groups) > limit {
		groups = groups[1:]
		older = groups[0].line.offset
	} else if !chunk.atStart {
		groups = wholeGroups(groups, false)
		if len(groups) > 0 {
			older = groups[0].line.offset
		}
	}
	stats.ms = time.Since(began).Milliseconds()
	logHistoryChunk(conversationID, before, chunk, len(groups), older, stats.ms)
	return groups, older, stats, nil
}

// readHistoryEntryGroup finds the group published by the result line with
// this entry id, reading back from the end until the line and the group
// before it are in hand.
func (f *TranscriptFiles) readHistoryEntryGroup(ctx context.Context, conversationID, entryID string) (historyGroup, historyReadStats, error) {
	began := time.Now()
	var group historyGroup
	var found bool
	var selectErr error
	chunk, err := f.readHistoryChunk(ctx, conversationID, 0, func(chunk historyChunk) bool {
		line, ok := chunk.state.byID[entryID]
		if !ok {
			return false
		}
		position := 0
		for i := len(chunk.state.ordered) - 1; i >= 0; i-- {
			if chunk.state.ordered[i].EntryID == line.EntryID {
				position = i + 1
				break
			}
		}
		groups, err := historyGroupsOf(ctx, conversationID, chunk.state, position+1, 2)
		if err != nil {
			selectErr = err
			return true
		}
		if n := len(groups); n > 0 && groups[n-1].line.EntryID == entryID {
			group, found = groups[n-1], true
		}
		return len(groups) == 2 || chunk.atStart
	})
	stats := historyReadStats{source: "chunk", fileBytes: chunk.size, decodedLines: chunk.lines, decodedBytes: chunk.read, ms: time.Since(began).Milliseconds()}
	if err == nil {
		err = selectErr
	}
	if err != nil {
		return group, stats, err
	}
	if !found {
		return group, stats, historyEntryMissing()
	}
	return group, stats, nil
}

// wholeGroups is groups (oldest first) without the oldest when the read did
// not reach the file start and that group is a result line that committed a
// message pair the chunk does not hold: its messages are older than the chunk.
func wholeGroups(groups []historyGroup, atStart bool) []historyGroup {
	if atStart || len(groups) == 0 {
		return groups
	}
	oldest := groups[0]
	if oldest.pair[0].Message != nil || oldest.line.Kind != "result" {
		return groups
	}
	var r commitCoordinates
	if json.Unmarshal(oldest.line.Result, &r) == nil && r.HeadID != "" {
		return groups[1:]
	}
	return groups
}

func logHistoryChunk(conversationID string, before int64, chunk historyChunk, groups int, older, ms int64) {
	slog.Default().Debug("conversation history chunk read", "module", string(seam.ModuleConversation), "conversation_id", conversationID,
		"before_byte", before, "file_bytes", chunk.size, "bytes_read", chunk.read, "lines_decoded", chunk.lines,
		"reached_file_start", chunk.atStart, "groups", groups, "older_byte", older, "elapsed_ms", ms)
}
