package seam

import "context"

// ConversationHistoryRequest reads older durable history for this endpoint's
// already-open conversation. The cursor carries the observation to continue;
// an empty one reads the newest page.
type ConversationHistoryRequest struct {
	Endpoint       SurfaceEndpoint `json:"-"`
	ConversationID OpaqueID        `json:"conversation_id"`
	OlderCursor    string          `json:"older_cursor"`
	// ExpandEntryID, instead of a cursor, reads one history item back whole:
	// the page that carried it shortened its long tool results, and this reply
	// holds that same item with every result in full. It has no older cursor.
	ExpandEntryID string `json:"expand_entry_id,omitempty"`
	// ExpandToolCallID, with ExpandEntryID, names the one tool call wanted in
	// full. The item's other long results stay shortened: a turn with
	// thousands of calls is tens of megabytes whole.
	ExpandToolCallID OpaqueID `json:"expand_tool_call_id,omitempty"`
}

type ConversationHistoryPage struct {
	Items       []ConversationHistoryItem `json:"items"`
	OlderCursor string                    `json:"older_cursor,omitempty"`
}

// A committed turn keeps its input and response together. A terminal-only
// turn contains the retained admission, when present, and its terminal result.
// TerminalFrames are historical presentation evidence, not delivery frames.
type ConversationHistoryItem struct {
	EntryID        string              `json:"entry_id"`
	Entries        []TranscriptEntry   `json:"entries,omitempty"`
	TerminalFrames []ConversationFrame `json:"terminal_frames,omitempty"`
}

type ConversationHistoryReader interface {
	ReadConversationHistory(context.Context, ConversationHistoryRequest) (ConversationHistoryPage, error)
}
