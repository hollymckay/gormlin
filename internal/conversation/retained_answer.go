package conversation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadRetainedAnswer exports only a completed operation's committed assistant
// text. The read snapshot closes before the caller can enter Palace storage.
func ReadRetainedAnswer(ctx context.Context, db *homes.Homes, endpoint seam.SurfaceEndpoint, ref seam.BrowserAnswerReference) (seam.PalaceAnswerImport, error) {
	if db == nil {
		return seam.PalaceAnswerImport{}, fmt.Errorf("retained answer authority unavailable")
	}
	files, _, err := transcriptFilesForAuthority(ctx, db)
	if err != nil {
		return seam.PalaceAnswerImport{}, err
	}
	return readRetainedAnswer(ctx, endpoint, ref, files)
}

// readRetainedAnswer reads the completed assistant message from the
// conversation's transcript file.
func readRetainedAnswer(ctx context.Context, endpoint seam.SurfaceEndpoint, ref seam.BrowserAnswerReference, fileStores ...*TranscriptFiles) (seam.PalaceAnswerImport, error) {
	var out seam.PalaceAnswerImport
	if ref.OperationID == "" || ref.ConversationID == "" {
		return out, fmt.Errorf("retained answer authority unavailable")
	}
	files, err := settledFiles(fileStores...)
	if err != nil {
		return out, err
	}
	pair, err := files.operationMessages(ctx, ref.ConversationID, ref.OperationID)
	answer := pair[1]
	if err != nil {
		return out, fmt.Errorf("read completed answer message: %w", err)
	}
	messageID, raw := answer.MessageID, answer.Content
	if messageID == "" {
		return out, fmt.Errorf("read completed answer message: operation %s has no completed assistant message", ref.OperationID)
	}
	text, err := retainedAnswerText(raw)
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(text) == "" {
		return out, fmt.Errorf("completed answer has no retained text to save")
	}
	out = seam.PalaceAnswerImport{
		Source:  seam.RetainedAnswerSource{PrincipalID: string(endpoint.PrincipalID), ConversationID: ref.ConversationID, OperationID: ref.OperationID, MessageID: messageID},
		Subject: "Browser answer", Content: text, ObservedURL: ref.ObservedURL,
	}
	out.SourceKey = answerDigest([]string{"browser-answer-v1", out.Source.PrincipalID, out.Source.ConversationID, out.Source.OperationID})
	out.PayloadDigest = answerDigest([]string{messageID, out.Subject, text, out.ObservedURL})
	return out, nil
}

func answerDigest(parts []string) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(parts) // []string is always JSON encodable.
	digest := sha256.Sum256(bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'}))
	return hex.EncodeToString(digest[:])
}

// Match transcriptCanonical.responseMessage and browserAnswerModel.answerContent:
// adjacent text joins directly; a rendered non-text segment breaks that run.
// Tool results updating a previous call do not insert a new segment.
func retainedAnswerText(raw []byte) (string, error) {
	var content struct {
		Blocks []struct {
			Type      string  `json:"type"`
			Text      *string `json:"text"`
			URI       *string `json:"uri"`
			MediaType *string `json:"media_type"`
			Filename  *string `json:"filename"`
			ToolCall  *struct {
				ID string `json:"id"`
			} `json:"tool_call"`
			ToolResult *struct {
				ID string `json:"tool_call_id"`
			} `json:"tool_result"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &content); err != nil {
		return "", fmt.Errorf("decode retained answer: %w", err)
	}
	var runs []string
	lastText := false
	tools := make(map[string]bool)
	for _, block := range content.Blocks {
		switch block.Type {
		case "text":
			if block.Text == nil {
				continue
			}
			if lastText {
				runs[len(runs)-1] += *block.Text
			} else {
				runs = append(runs, *block.Text)
			}
			lastText = true
		case "reasoning":
			if block.Text != nil {
				lastText = false
			}
		case "image":
			if block.URI != nil && *block.URI != "" && block.MediaType != nil && block.Filename != nil {
				lastText = false
			}
		case "tool_use":
			if block.ToolCall != nil && block.ToolCall.ID != "" {
				tools[block.ToolCall.ID] = true
				lastText = false
			}
		case "tool_result":
			if block.ToolResult != nil && block.ToolResult.ID != "" && !tools[block.ToolResult.ID] {
				lastText = false
			}
		}
	}
	return strings.Join(runs, "\n\n"), nil
}
