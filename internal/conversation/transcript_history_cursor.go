package conversation

import (
	"encoding/base64"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// historyCursor is where the next older history page starts: the byte offset
// of a line in the conversation's transcript. The file is only appended to,
// so the offset stays good.
type historyCursor struct {
	TranscriptID string `json:"t"`
	BeforeByte   int64  `json:"o"`
}

// encodeHistoryCursor is the older cursor of a page; empty when nothing is older.
func encodeHistoryCursor(transcriptID string, before int64) (string, error) {
	if before <= 0 {
		return "", nil
	}
	payload, err := json.Marshal(historyCursor{TranscriptID: transcriptID, BeforeByte: before})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func decodeHistoryCursor(raw string) (historyCursor, error) {
	invalid := func() (historyCursor, error) {
		return historyCursor{}, journalError(seam.CodeProtocolUnqualified, "history_cursor_invalid", "The saved history position could not be read. Refresh this conversation to try again.")
	}
	if raw == "" || len(raw) > 2048 {
		return invalid()
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return invalid()
	}
	var c historyCursor
	if err := json.Unmarshal(payload, &c); err != nil || c.TranscriptID == "" || c.BeforeByte < 1 {
		return invalid()
	}
	return c, nil
}

func historyCursorStale() error {
	return journalError(seam.CodeAttachmentStale, "history_cursor_stale", "The saved history position is for another conversation. Refresh this conversation to try again.")
}
