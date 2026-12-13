package conversation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// decodeTranscriptLine reads one complete line (its newline is optional). A
// line is taken as it is written: nothing checks which conversation or file
// it claims to belong to. lineNumber only names the line in an error; a
// negative one is -(byte offset)-1.
func decodeTranscriptLine(raw []byte, lineNumber int, conversationID, transcriptID string) (transcriptFileLine, error) {
	var line transcriptFileLine
	body := bytes.TrimSuffix(raw, []byte{'\n'})
	if err := json.Unmarshal(body, &line); err != nil {
		if lineNumber < 0 {
			return line, fmt.Errorf("decode conversation transcript %q at byte offset %d: %w", transcriptID, -lineNumber-1, err)
		}
		return line, fmt.Errorf("decode conversation transcript %q line %d: %w", transcriptID, lineNumber, err)
	}
	// Historical writers sometimes stated the operation only on the
	// envelope or only on its message.
	if line.Kind == "message" && line.Message != nil {
		if line.OperationID == "" {
			line.OperationID = line.Message.OperationID
		}
		if line.Message.OperationID == "" {
			line.Message.OperationID = line.OperationID
		}
	}
	if err := validateTranscriptLine(line, conversationID, transcriptID); err != nil {
		return line, fmt.Errorf("conversation transcript %q line %d: %w", transcriptID, lineNumber, err)
	}
	return line, nil
}

// validateTranscriptLine refuses only a line the readers cannot use: a
// message line without its message, or a line with no entry id.
func validateTranscriptLine(line transcriptFileLine, _, _ string) error {
	if line.EntryID == "" {
		return errors.New("line has no entry id")
	}
	if line.Kind == "message" && line.Message == nil {
		return errors.New("message line has no message")
	}
	return nil
}
