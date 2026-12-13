package conversation

import "context"

type historyLimitKey struct{}

const (
	// historyPageBytes bounds one history page: groups are added newest first
	// until the next would take the page past it (the first group is always
	// kept, so a page is never empty). A page of twenty turns with their tool
	// work was 5 MB and took the UI half a second to draw.
	historyPageBytes = 512 << 10
	// historySelectBytes bounds how much message-line text one read decodes to
	// choose a page: more than the page can hold once long tool results are
	// shortened, so the page is full, but not the whole history.
	historySelectBytes = 8 << 20
	// A tool result bigger than historyResultKeepBytes goes out as its first
	// historyResultPreviewBytes plus a marker; the full result is read back on
	// request (journal_history_expand.go).
	historyResultKeepBytes    = 16 << 10
	historyResultPreviewBytes = 4 << 10
)

// historyReadStats says how a page's groups were read, for the one log line a
// page writes.
type historyReadStats struct {
	source       string // "chunk" (read back from the file's end) or "window" (the read window, for an older phone)
	ms           int64
	fileBytes    int64
	decodedLines int
	decodedBytes int64 // bytes read from the file
}

// WithHistoryLimit asks the next paged history read on ctx for at most n
// groups instead of the default page. A surface on a slow link (the phone
// view) uses it so its first screen is newest-first and small; older groups
// arrive through the ordinary older cursor. n <= 0 leaves the default.
func WithHistoryLimit(ctx context.Context, n int) context.Context {
	if n <= 0 {
		return ctx
	}
	return context.WithValue(ctx, historyLimitKey{}, n)
}

// historyLimit is the group count of one history page for ctx. A requested
// limit never exceeds the default page.
func historyLimit(ctx context.Context) int {
	if n, ok := ctx.Value(historyLimitKey{}).(int); ok && n > 0 && n < conversationHistoryLimit {
		return n
	}
	return conversationHistoryLimit
}
