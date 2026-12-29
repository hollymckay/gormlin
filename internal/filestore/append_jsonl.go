package filestore

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// AppendJSONL appends v to rel as one line and syncs it. A torn final line
// left by a crash is cut off first and logged, so the new line never glues
// onto half of an old one.
func (s *Store) AppendJSONL(rel string, v any) error {
	_, err := s.AppendLocated(rel, v)
	return err
}

// LinePosition is the byte range of a JSON value, excluding its newline.
type LinePosition struct {
	Offset int64
	Length int
}

// AppendLocated returns the position used by the append itself, after tail repair.
func (s *Store) AppendLocated(rel string, v any) (pos LinePosition, err error) {
	data, err := encodeJSONLLine(rel, v)
	if err != nil {
		return pos, err
	}
	pos.Length = len(data)
	uncertain, err := s.appendJSONL(rel, append(data, '\n'), &pos.Offset)
	if uncertain && err != nil {
		return pos, &AppendUncertainError{Path: rel, Cause: err}
	}
	return pos, err
}

// ContainsJSONL reports whether rel contains the exact encoded line for v.
func (s *Store) ContainsJSONL(rel string, v any) (bool, error) {
	pos, err := s.FindJSONL(rel, v)
	return pos.Length > 0, err
}

// FindJSONL returns the exact encoded line's byte range, or a zero length.
func (s *Store) FindJSONL(rel string, v any) (LinePosition, error) {
	want, err := encodeJSONLLine(rel, v)
	if err != nil {
		return LinePosition{}, err
	}
	var found LinePosition
	var offset int64
	err = s.ReadJSONL(rel, func(line []byte) error {
		if bytes.Equal(line, want) {
			found = LinePosition{Offset: offset, Length: len(line)}
		}
		offset += int64(len(line) + 1)
		return nil
	})
	return found, err
}

// SetAppendAfterWriteHook injects a post-write failure for exercising uncertain
// append recovery. Production callers should leave it unset.
func (s *Store) SetAppendAfterWriteHook(hook func(string) error) { s.appendAfterWrite = hook }

// SetReadJSONLHook injects a JSONL read failure for reconciliation tests.
func (s *Store) SetReadJSONLHook(hook func(string) error) { s.readJSONLHook = hook }

func (s *Store) appendJSONL(rel string, data []byte, offset *int64) (uncertain bool, err error) {
	path, err := s.Path(rel)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, fmt.Errorf("create folder for %s: %w", rel, err)
	}
	file, err := s.openForAppend(rel, path) // retries a Windows sharing refusal (append_retry.go)
	if err != nil {
		return false, fmt.Errorf("open %s: %w", rel, err)
	}
	defer file.Close()
	if err := s.cutTornTail(rel, file); err != nil {
		return false, err
	}
	at, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return false, fmt.Errorf("seek %s: %w", rel, err)
	}
	*offset = at
	if n, err := file.Write(data); err != nil {
		return n > 0, fmt.Errorf("append %s: %w", rel, err)
	} else if n != len(data) {
		return n > 0, fmt.Errorf("append %s: %w", rel, io.ErrShortWrite)
	}
	if s.appendAfterWrite != nil {
		if err := s.appendAfterWrite(rel); err != nil {
			return true, fmt.Errorf("append %s: %w", rel, err)
		}
	}
	if err := file.Sync(); err != nil {
		return true, fmt.Errorf("sync %s: %w", rel, err)
	}
	return false, nil
}

// cutTornTail truncates the file after its last newline when the final line
// has none (a crash mid-append).
func (s *Store) cutTornTail(rel string, file *os.File) error {
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err != nil {
		return fmt.Errorf("read end of %s: %w", rel, err)
	}
	if last[0] == '\n' {
		return nil
	}
	start := info.Size() - MaxLineBytes - 1
	if start < 0 {
		start = 0
	}
	tail := make([]byte, info.Size()-start)
	if _, err := file.ReadAt(tail, start); err != nil {
		return fmt.Errorf("read torn tail of %s: %w", rel, err)
	}
	keep := start + int64(bytes.LastIndexByte(tail, '\n')+1)
	if err := file.Truncate(keep); err != nil {
		return fmt.Errorf("cut torn tail of %s: %w", rel, err)
	}
	s.log.Warn("filestore torn line cut", "module", "filestore", "path", rel, "dropped_bytes", info.Size()-keep, "cause", "interrupted write", "effect", "incomplete final line dropped")
	return nil
}
