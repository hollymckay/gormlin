package conversation

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A bulk reader (a Jobs run's transcript evidence, read once per finished run
// and then kept in the object store) reads a conversation once and never
// again. It reads through the parse cache when the cache holds the
// conversation; otherwise it parses the file for this read only and the
// parsed state is garbage as soon as the read returns. The run evidence
// export used to read through the cache and left every transcript it read in
// it (gormlin_bugs:275).

// onceView is the transcript files a one-time read of conversationID should
// read: f itself when its cache holds the conversation, else a private view
// holding only a fresh parse of it. The parse runs under the conversation's
// lock, so it never sees half of an append.
func (f *TranscriptFiles) onceView(ctx context.Context, conversationID, site string) (*TranscriptFiles, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, transcriptID, err := f.path(conversationID)
	if err != nil {
		return nil, err
	}
	unlock := f.lockConv(conversationID, site)
	defer unlock()
	if f.openState(conversationID) != nil {
		noteTranscriptRead(site, readAvoided, "parse_cache", 0, 0)
		return f, nil
	}
	started := time.Now()
	state, read, err := f.readTranscriptWindow(ctx, path, conversationID, transcriptID)
	if err != nil {
		return nil, err
	}
	f.logParsed(conversationID, read, state, time.Since(started), parseNotKept)
	return f.viewOf(conversationID, state), nil
}

// viewOf is a read-only view of f's folder that holds one parsed state and
// nothing else. It registers no Discord routes and is dropped with its state.
func (f *TranscriptFiles) viewOf(conversationID string, state *transcriptFileState) *TranscriptFiles {
	return &TranscriptFiles{root: f.root, placementRoot: f.placementRoot, quiet: true,
		open: map[string]*transcriptFileState{conversationID: state}}
}

// loadTranscriptOnce is loadTranscript for a one-time reader.
func (s *Store) loadTranscriptOnce(ctx context.Context, conversationID seam.OpaqueID, site string) (seam.Transcript, error) {
	files := s.transcriptFiles
	if files == nil {
		opened, _, err := transcriptFilesForAuthority(ctx, s.homes)
		if err != nil {
			return seam.Transcript{}, err
		}
		files = opened
	}
	view, err := files.onceView(ctx, string(conversationID), site)
	if err != nil {
		return seam.Transcript{}, err
	}
	t, err := loadTranscript(ctx, string(conversationID), view)
	if err != nil {
		return seam.Transcript{}, err
	}
	return transcriptToSeam(t)
}
