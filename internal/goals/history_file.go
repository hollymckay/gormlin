package goals

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/filestore"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// HistoryExt is the goal history sidecar: jobs/goal/<goal id>.history, beside the goal file. It is one of jobfiles'
// declared sidecars, so archive moves it with the goal, unarchive brings it back and delete removes it. The
// reader below looks in jobs/goal/, then the legacy flat jobs/archive/goal/, then jobs/archive/goal/<YYYY-MM>/.
const HistoryExt = jobfiles.HistoryExt

// historyPath is the sidecar's absolute path: the archive folder when only a file there exists, otherwise the
// active folder (also where a new sidecar is created).
func historyPath(files *filestore.Store, id string) (string, error) {
	if files == nil {
		return "", fmt.Errorf("goals: authority unavailable")
	}
	active, err := files.Path(jobfiles.KindFolder(KindGoal) + "/" + id + HistoryExt)
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(active); statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
		return active, nil
	}
	folders, err := jobfiles.KindArchiveFolders(files.Root(), KindGoal)
	if err != nil {
		return "", err
	}
	for _, folder := range folders {
		archive, err := files.Path(folder + "/" + id + HistoryExt)
		if err != nil {
			return "", err
		}
		if _, err = os.Stat(archive); err == nil || !errors.Is(err, os.ErrNotExist) {
			return archive, err
		}
	}
	return active, nil
}

// readSidecar gives each complete line of the sidecar, in order, with the offset it ends at, and returns the file's
// length. It holds one line at a time: line.Rec is only valid during the call. A missing sidecar has no lines. Bytes
// after the last newline are a write that never finished; they are not given as a line, and the length still counts
// them so the caller can cut them.
func readSidecar(ctx context.Context, path string, each func(line histLine, end int64) error) (size int64, err error) {
	f, err := openHistory(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(scanReader{ctx, f}, 64<<10)
	var raw []byte
	var line histLine
	var offset int64
	for {
		part, err := r.ReadSlice('\n')
		raw = append(raw, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		offset += int64(len(raw))
		if len(bytes.TrimSpace(raw)) > 0 {
			line = histLine{Rec: line.Rec[:0]}
			if err = json.Unmarshal(raw, &line); err != nil {
				return 0, fmt.Errorf("goals: history line ending at byte %d is unreadable: %w", offset, err)
			}
			if err = each(line, offset); err != nil {
				return 0, err
			}
		}
		raw = raw[:0]
	}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// appendSidecar writes lines at the end of the sidecar, which must be exactly want bytes long: anything past
// that is what an earlier failed save left (its goal file never landed), and is cut first. overwrite replaces
// the whole file instead (the one-time move of a legacy goal's history). It syncs before returning.
func appendSidecar(path string, lines []byte, want int64, overwrite bool) error {
	flags := os.O_CREATE | os.O_WRONLY
	if overwrite {
		flags |= os.O_TRUNC
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("goals: create history folder: %w", err)
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return fmt.Errorf("goals: open history: %w", err)
	}
	defer f.Close()
	if !overwrite {
		info, err := f.Stat()
		if err != nil {
			return fmt.Errorf("goals: stat history: %w", err)
		}
		if info.Size() != want {
			if err = f.Truncate(want); err != nil {
				return fmt.Errorf("goals: cut history to %d bytes: %w", want, err)
			}
		}
	}
	if _, err = f.WriteAt(lines, want); err != nil {
		return fmt.Errorf("goals: append history: %w", err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("goals: sync history: %w", err)
	}
	return nil
}

// lineOf is one record's JSON as a sidecar line, newline included.
func lineOf(list string, index int, raw []byte) ([]byte, error) {
	line, err := json.Marshal(histLine{List: list, Index: index, Rec: raw})
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// applyLine puts one sidecar line's record into h.
func applyLine(h *goalHistory, line histLine) error {
	l, ok := histListNamed(line.List)
	if !ok {
		return fmt.Errorf("goals: history names an unknown list %q", line.List)
	}
	if err := l.put(h, line.Index, line.Rec); err != nil {
		return fmt.Errorf("goals: history %s: %w", line.List, err)
	}
	return nil
}

// A page keeps its open handle, so a reader sees either the old sidecar or
// the complete repair. Never remove a durable membership from the live file.
func (s *Store) repairSidecar(g *goal, path string, committed int64, tail []byte) error {
	src, err := openHistory(path)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".goal-repair-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = io.CopyN(tmp, src, committed); err == nil {
		_, err = tmp.Write(tail)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Only the final rename and publication share the lock. The replacement
	// is real even if a subsequent append or goal body write fails.
	a, id := &s.attr, g.id()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err = replaceHistory(tmp.Name(), path); err != nil {
		return err
	}
	if r := a.loading[id]; r != nil {
		r.stale = true
	}
	if row := a.rows[id]; row.layout != nil {
		row.layout, row.needsLayout = nil, true
		a.publishLocked(id, row, a.pending[id], nil)
	}
	g.layout = nil
	return nil
}
