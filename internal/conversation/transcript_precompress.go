package conversation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// errTranscriptChanged says the transcript was appended to between being compressed and being archived.
var errTranscriptChanged = errors.New("the transcript was appended to while it was being compressed")

// precompressed is a transcript's gzip copy made with no lock held, waiting beside its archive name.
// The storage sweep compresses first and takes the conversation locks only for the last check and the rename,
// so a large transcript never keeps the global conversation action lock for the length of its compression.
type precompressed struct {
	temp          string
	src           os.FileInfo // the transcript as it was when compression began
	read, written int64
	used          bool
}

func sameTranscript(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// precompress compresses the active transcript to a temporary file in the archive folder. It takes no lock. It
// fails with errTranscriptChanged when the transcript moved on while it was read, and leaves nothing behind.
func (f *TranscriptFiles) precompress(conversationID string) (*precompressed, error) {
	from, _, err := f.path(conversationID)
	if err != nil {
		return nil, err
	}
	to := filepath.Join(f.archiveRoot(), transcriptFileName(conversationID))
	src, err := os.Stat(from)
	if err != nil {
		return nil, fmt.Errorf("compress transcript of conversation %s: %w", conversationID, err)
	}
	if err := os.MkdirAll(f.archiveRoot(), 0o700); err != nil {
		return nil, fmt.Errorf("create transcript archive folder: %w", err)
	}
	temp, read, written, err := writeTemp(from, to+gzSuffix, gzipTransform)
	if err != nil {
		return nil, fmt.Errorf("compress transcript of conversation %s: %w", conversationID, err)
	}
	pre := &precompressed{temp: temp, src: src, read: read, written: written}
	if after, statErr := os.Stat(from); statErr != nil || read != src.Size() || !sameTranscript(src, after) {
		pre.discard()
		return nil, fmt.Errorf("compress transcript of conversation %s: %w", conversationID, errTranscriptChanged)
	}
	return pre, nil
}

// place renames the compressed copy to gzTo when hot, the transcript as it is now, is still the file that was
// compressed. The caller holds the conversation's locks. A transcript that changed discards the copy.
func (p *precompressed) place(hot os.FileInfo, gzTo string) (read, written int64, err error) {
	if !sameTranscript(p.src, hot) {
		p.discard()
		return 0, 0, errTranscriptChanged
	}
	if err = os.Rename(p.temp, gzTo); err != nil {
		p.discard()
		return 0, 0, fmt.Errorf("move the compressed copy into the archive: %w", err)
	}
	p.used = true
	return p.read, p.written, nil
}

// discard removes the temporary file unless it was renamed into place.
func (p *precompressed) discard() {
	if p != nil && !p.used {
		_ = os.Remove(p.temp)
	}
}
