package conversation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// summaryBook is this process's copy of one transcript folder's summaries and
// what it did with them. Every TranscriptFiles over the folder (the active
// view and the archive views made on demand) shares the folder's book.
type summaryBook struct {
	mu       sync.Mutex
	entries  map[string]*transcriptSummary
	gen      map[string]uint64 // changes when this process changes the transcript
	dirty    map[string]bool   // entries newer than their saved file
	building map[string]chan struct{}
	stats    summaryStats
	writeMu  sync.Mutex // orders saves, so the last save is the newest entry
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
	value, _ := summaryBooks.LoadOrStore(summaryBookKey(root), &summaryBook{entries: map[string]*transcriptSummary{}, gen: map[string]uint64{},
		dirty: map[string]bool{}, building: map[string]chan struct{}{}, stats: newSummaryStats()})
	return value.(*summaryBook)
}

func (f *TranscriptFiles) book() *summaryBook { return summaryBookFor(f.root) }

// summaryOf returns the summary of the transcript as info describes it: the
// one held in memory, else the saved one, else one made from the transcript
// and saved. Two askers of one transcript share one read; the asker waits.
func (f *TranscriptFiles) summaryOf(ctx context.Context, id string, info os.FileInfo) (*transcriptSummary, error) {
	b := f.book()
	for {
		b.mu.Lock()
		held := b.entries[id]
		if held.describes(info) {
			b.mu.Unlock()
			return held, nil
		}
		if wait := b.building[id]; wait != nil {
			b.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		b.building[id] = done
		gen := b.gen[id]
		b.mu.Unlock()
		sum, rebuilt, err := f.loadOrBuildSummary(ctx, id, held)
		b.mu.Lock()
		delete(b.building, id)
		close(done)
		if err == nil && b.gen[id] == gen {
			b.entries[id] = sum
		} else if err == nil && b.entries[id] != nil {
			sum = b.entries[id] // this process appended meanwhile; its entry is newer
		}
		b.mu.Unlock()
		if rebuilt {
			f.saveSummary(id)
		}
		return sum, err
	}
}

// loadOrBuildSummary reads the transcript's state now, then uses held or the
// saved summary when one describes it, or makes one from the transcript.
func (f *TranscriptFiles) loadOrBuildSummary(ctx context.Context, id string, held *transcriptSummary) (*transcriptSummary, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	path, _, err := f.path(id)
	if err != nil {
		return nil, false, err
	}
	info, err := statTranscript(path)
	if err != nil {
		return nil, false, err
	}
	if held.describes(info) {
		return held, false, nil // the folder listing was older than the entry
	}
	b := f.book()
	file, err := f.summaryPath(id)
	if err != nil {
		return nil, false, err
	}
	saved, missing, readErr := readSummaryFile(file)
	reason, cause := "summary_changed", ""
	switch {
	case missing:
		reason = "summary_missing"
	case readErr != nil:
		reason, cause = "summary_unreadable", readErr.Error()
	case saved.describes(info):
		b.mu.Lock()
		b.stats.reused++
		b.mu.Unlock()
		return saved, false, nil
	}
	started := time.Now()
	sum, err := f.buildSummary(id, path)
	if err != nil {
		return nil, false, err
	}
	b.mu.Lock()
	b.stats.rebuilt[reason]++
	b.stats.parsed[reason]++
	b.dirty[id] = true
	b.mu.Unlock()
	level := slog.LevelDebug
	if reason == "summary_unreadable" {
		level = slog.LevelInfo
	}
	slog.Default().Log(ctx, level, "conversation transcript summary rebuilt", "module", string(seam.ModuleConversation),
		"conversation_id", id, "reason", reason, "cause", cause, "transcript_bytes", sum.Size, "lines", sum.Lines,
		"transcript_unreadable", sum.Unreadable != "", "elapsed_ms", time.Since(started).Milliseconds())
	return sum, true, nil
}

// buildSummary parses the transcript and summarizes it. A transcript that
// changes while it is read is read again, so the summary names the size and
// time of exactly the lines it holds. One that cannot be parsed gets a
// summary naming why.
func (f *TranscriptFiles) buildSummary(id, path string) (*transcriptSummary, error) {
	_, transcriptID, err := f.path(id)
	if err != nil {
		return nil, err
	}
	for {
		before, err := statTranscript(path)
		if err != nil {
			return nil, err
		}
		state, _, parseErr := f.readTranscriptWindow(context.Background(), path, id, transcriptID)
		after, err := statTranscript(path)
		if err != nil {
			return nil, err
		}
		if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			slog.Default().Debug("conversation transcript changed while its summary was made; it is read again", "module", string(seam.ModuleConversation),
				"conversation_id", id, "bytes_before", before.Size(), "bytes_after", after.Size())
			continue
		}
		var ioErr *fs.PathError
		if errors.As(parseErr, &ioErr) {
			return nil, parseErr // the file could not be read now; nothing is saved about it
		}
		sum := &transcriptSummary{Version: transcriptSummaryVersion}
		if parseErr != nil {
			sum.Unreadable = parseErr.Error()
		} else {
			sum = summarizeState(id, state)
		}
		sum.Size, sum.ModTime = after.Size(), after.ModTime().UnixNano()
		return sum, nil
	}
}

// saveSummary writes the newest summary this process holds for id when it is
// newer than the saved one. A failed save is logged; the summary is made
// again from the transcript when next needed.
func (f *TranscriptFiles) saveSummary(id string) {
	b := f.book()
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	b.mu.Lock()
	sum := b.entries[id]
	dirty := b.dirty[id] && sum != nil
	delete(b.dirty, id)
	b.mu.Unlock()
	if !dirty {
		return
	}
	path, err := f.summaryPath(id)
	if err == nil {
		err = writeSummaryFile(path, sum)
	}
	if err != nil {
		slog.Default().Info("conversation transcript summary not saved", "module", string(seam.ModuleConversation), "conversation_id", id,
			"cause", err.Error(), "effect", "the summary is made again from the transcript the next time it is needed")
	}
}

// noteAppendedLocked brings the conversation's summary up to the lines just
// appended to state. The caller holds f.mu, so no other append to it runs;
// saveSummary writes it once the lock is released.
func (f *TranscriptFiles) noteAppendedLocked(id, path string, state *transcriptFileState) {
	b := f.book()
	info, err := os.Stat(path)
	var sum *transcriptSummary
	if err == nil {
		sum = summarizeState(id, state)
		sum.Size, sum.ModTime = info.Size(), info.ModTime().UnixNano()
		f.noteCachedSize(id, state, info.Size()) // the parse cache's budget counts the grown file
	}
	b.mu.Lock()
	b.gen[id]++
	if sum != nil {
		b.entries[id], b.dirty[id] = sum, true
	} else {
		delete(b.entries, id)
	}
	b.mu.Unlock()
	if err != nil {
		slog.Default().Debug("conversation transcript summary not updated after an append", "module", string(seam.ModuleConversation),
			"conversation_id", id, "cause", err.Error(), "effect", "the summary is made again from the transcript the next time it is needed")
	}
}

// moveSummary follows a transcript moved from one folder to another: the
// summary file goes along (a rename keeps the transcript's size and time),
// and neither book keeps an entry for it. A summary that does not move is
// made again where the transcript now is.
func (f *TranscriptFiles) moveSummary(id, fromRoot, toRoot string) {
	own, err := f.summaryPath(id)
	if err != nil {
		return
	}
	from := filepath.Join(summaryHome(fromRoot, id), summaryFolder, filepath.Base(own))
	for _, b := range []*summaryBook{summaryBookFor(fromRoot), summaryBookFor(toRoot)} {
		b.mu.Lock()
		b.gen[id]++
		delete(b.entries, id)
		delete(b.dirty, id)
		b.mu.Unlock()
	}
	to := filepath.Join(summaryHome(toRoot, id), summaryFolder, filepath.Base(from))
	err = os.MkdirAll(filepath.Dir(to), 0o700)
	if err == nil {
		err = os.Rename(from, to)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Default().Debug("conversation transcript summary not moved with its transcript", "module", string(seam.ModuleConversation),
			"conversation_id", id, "cause", err.Error(), "effect", "it is made again from the transcript where it now is")
	}
}

// summaryHome is the folder whose summaries/ holds id's summary for the transcripts folder root: root itself, or, for
// the archive, the month folder its archived transcript is in (transcript_archive_months.go).
func summaryHome(root, id string) string {
	if isArchiveRoot(root) {
		return archiveDirOf(root, id)
	}
	return root
}

// dropTranscriptSummary forgets the summary of a transcript of folder root
// that was deleted.
func dropTranscriptSummary(root, id string) {
	f := &TranscriptFiles{root: root}
	b := f.book()
	b.mu.Lock()
	b.gen[id]++
	delete(b.entries, id)
	delete(b.dirty, id)
	b.mu.Unlock()
	if path, err := f.summaryPath(id); err == nil {
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Default().Debug("conversation transcript summary of a deleted transcript not removed", "module", string(seam.ModuleConversation),
				"conversation_id", id, "cause", fmt.Sprint(err))
		}
	}
}
