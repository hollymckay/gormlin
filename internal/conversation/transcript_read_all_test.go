package conversation

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readTranscriptFile reads every line of a transcript file. Tests use it to
// look at what a file holds; the host never reads a whole transcript
// (transcript_window.go). strict refuses a missing file and a torn tail.
func readTranscriptFile(path, conversationID, transcriptID string, strict bool) (*transcriptFileState, error) {
	state := &transcriptFileState{byID: make(map[string]transcriptFileLine)}
	file, _, err := openTranscriptStream(path)
	if errors.Is(err, os.ErrNotExist) && !strict {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for lineNumber := 1; ; lineNumber++ {
		raw, readErr := reader.ReadBytes('\n')
		if len(raw) > 0 {
			if raw[len(raw)-1] != '\n' {
				if strict {
					return nil, fmt.Errorf("transcript %q has an incomplete final line %d: %w", transcriptID, lineNumber, io.ErrUnexpectedEOF)
				}
				state.tailUncertain = true
				break
			}
			line, err := decodeTranscriptLine(raw, lineNumber, conversationID, transcriptID)
			if err != nil {
				return nil, err
			}
			state.byID[line.EntryID] = line
			state.ordered = append(state.ordered, line)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	return state, nil
}

func loadTranscriptFile(path, conversationID, transcriptID string) (*transcriptFileState, error) {
	return readTranscriptFile(path, conversationID, transcriptID, false)
}

func errText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func writeCorpusFile(t *testing.T, dir, id string, lines []transcriptFileLine) {
	t.Helper()
	transcriptID, err := TranscriptID(id)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		out.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "gen-"+strings.TrimPrefix(transcriptID, "gen:")+".jsonl"), []byte(out.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
