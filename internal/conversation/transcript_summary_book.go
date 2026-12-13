package conversation

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// summaryBook is this process's in-memory summaries of one transcript
// folder. A summary is made from the head and tail of a transcript file
// (readTranscriptLite) the way Claude Code lists sessions, or from the read
// window a conversation already has in memory, and kept while the file keeps
// the size and time it was made from. Nothing is written to disk.
type summaryBook struct {
	mu      sync.Mutex
	entries map[string]*transcriptSummary
	stats   summaryStats
}

var summaryBooks sync.Map // folder -> *summaryBook

func summaryBookKey(root string) string {
	key := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

func summaryBookFor(root string) *summaryBook {
	value, _ := summaryBooks.LoadOrStore(summaryBookKey(root), &summaryBook{entries: map[string]*transcriptSummary{}, stats: newSummaryStats()})
	return value.(*summaryBook)
}

func (f *TranscriptFiles) book() *summaryBook { return summaryBookFor(f.root) }

// summaryOf is the summary of the transcript as info describes it: the one
// held in memory, else one made from the head and tail of the file.
func (f *TranscriptFiles) summaryOf(ctx context.Context, id string, info os.FileInfo) (*transcriptSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := f.book()
	b.mu.Lock()
	held := b.entries[id]
	b.mu.Unlock()
	if held.describes(info) {
		b.mu.Lock()
		b.stats.reused++
		b.mu.Unlock()
		return held, nil
	}
	path, _, err := f.path(id)
	if err != nil {
		return nil, err
	}
	sum, err := f.buildSummary(id, path)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.entries[id] = sum
	b.stats.rebuilt["summary_missing"]++
	b.stats.parsed["summary_missing"]++
	b.mu.Unlock()
	return sum, nil
}

// buildSummary summarizes the head and tail of the transcript file.
func (f *TranscriptFiles) buildSummary(id, path string) (*transcriptSummary, error) {
	_, transcriptID, err := f.path(id)
	if err != nil {
		return nil, err
	}
	info, err := statTranscript(path)
	if err != nil {
		return nil, err
	}
	state, err := readTranscriptLite(path, id, transcriptID)
	if err != nil {
		return nil, err
	}
	sum := summarizeState(id, state)
	sum.Size, sum.ModTime = info.Size(), info.ModTime().UnixNano()
	return sum, nil
}

// noteAppendedLocked keeps the conversation's summary in step with the read
// window an append just added a line to. The caller holds the conversation
// lock.
func (f *TranscriptFiles) noteAppendedLocked(id, path string, state *transcriptFileState) {
	b := f.book()
	info, err := os.Stat(path)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		delete(b.entries, id)
		return
	}
	sum := summarizeState(id, state)
	sum.Size, sum.ModTime = info.Size(), info.ModTime().UnixNano()
	b.entries[id] = sum
}

// forgetSummary drops what the book of folder root holds for id (the
// transcript was moved or deleted).
func forgetSummary(root, id string) {
	b := summaryBookFor(root)
	b.mu.Lock()
	delete(b.entries, id)
	b.mu.Unlock()
}
