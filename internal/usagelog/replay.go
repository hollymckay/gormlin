package usagelog

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// ReplayCoverage describes the bounded all-time startup replay, not a graph's
// requested date span. Unattributable failures do not invent per-request gaps.
type ReplayCoverage struct {
	Complete          bool
	ReplayMonths      int
	OmittedMonthFiles int
	UnreadableFiles   int
	UnreadableLines   int
	ListingFailed     bool
}

// Replay preserves the existing visit-only API for billing and other callers.
func (l *Log) Replay(visit func(Line)) { l.ReplayWithCoverage(visit) }

// ReplayWithCoverage calls visit in file order for readable, meaningful lines.
// Missing counters are valid unavailable evidence; an unidentifiable or
// unfinished request cannot reconstruct finalized accounting and is a gap.
func (l *Log) ReplayWithCoverage(visit func(Line)) ReplayCoverage {
	return l.Months(func(path string, c *ReplayCoverage) {
		l.ReadMonth(path, c, func(line Line, _ filestore.LinePosition) { visit(line) })
	})
}

// Months keeps one replay horizon and one coverage calculation for all readers.
func (l *Log) Months(each func(string, *ReplayCoverage)) ReplayCoverage {
	coverage := ReplayCoverage{Complete: true, ReplayMonths: ReplayMonths}
	names, err := l.files.List("usage", ".jsonl")
	if err != nil {
		coverage.Complete, coverage.ListingFailed = false, true
		l.log.Error("usage: month files unreadable", "effect", "no usage history is loaded this run", "module", "usage", "path", "usage", "decision", "skipped", "cause", err.Error())
		return coverage
	}
	if len(names) > ReplayMonths {
		coverage.Complete = false
		coverage.OmittedMonthFiles = len(names) - ReplayMonths
		l.log.Warn("usage: older month files not loaded", "effect", "all-time session standing is incomplete", "module", "usage", "path", "usage", "decision", "skipped",
			"files", len(names), "loaded", ReplayMonths, "bound", ReplayMonths)
		names = names[len(names)-ReplayMonths:]
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		each("usage/"+name, &coverage)
	}
	coverage.Complete = coverage.Complete && coverage.UnreadableFiles == 0 && coverage.UnreadableLines == 0
	return coverage
}

func (l *Log) ReadMonth(path string, coverage *ReplayCoverage, visit func(Line, filestore.LinePosition)) {
	f := l.OpenMonth(path, coverage)
	if f == nil {
		return
	}
	defer f.Close()
	l.ReadOpenMonth(path, f, coverage, visit)
}

func (l *Log) OpenMonth(path string, coverage *ReplayCoverage) *os.File {
	full, err := l.files.Path(path)
	var file *os.File
	if err == nil {
		file, err = os.Open(full)
	}
	if err != nil {
		l.unreadableMonth(path, coverage, err)
	}
	return file
}
func (l *Log) unreadableMonth(path string, coverage *ReplayCoverage, err error) {
	coverage.UnreadableFiles++
	l.log.Error("usage: month file unreadable", "module", "usage", "path", path, "decision", "stopped_file", "cause", err.Error())
}
func (l *Log) ReadOpenMonth(path string, file *os.File, coverage *ReplayCoverage, visit func(Line, filestore.LinePosition)) {
	var offset int64
	count, bad := 0, 0
	torn, err := replayLines(file, func(raw []byte) error {
		pos := filestore.LinePosition{Offset: offset, Length: len(raw)}
		offset += int64(len(raw) + 1)
		var line Line
		cause := ""
		if err := json.Unmarshal(raw, &line); err != nil {
			cause = err.Error()
		} else if line.Kind == "" {
			cause = "line kind is missing"
		} else if line.Kind == KindRequest && (line.Request == nil || line.Attempt == "" || line.Conversation == "" || line.Finished == nil || line.Finished.IsZero()) {
			cause = "request lacks finalized accounting identity or time"
		}
		if cause != "" {
			bad++
			l.log.Warn("usage: line unreadable", "module", "usage", "path", path, "decision", "skipped", "cause", cause)
			return nil
		}
		count++
		visit(line, pos)
		return nil
	})
	if torn {
		bad++
		l.log.Warn("usage: torn replay line skipped", "module", "usage", "path", path, "effect", "session history is incomplete")
	}
	coverage.UnreadableLines += bad
	if err != nil {
		l.unreadableMonth(path, coverage, err)
	}
	l.log.Info("usage: month replayed", "module", "usage", "path", path, "lines", count, "skipped", bad)
}

// Unlike a missing graph month, a listed replay file disappearing is a read
// failure. Reuse the usage log's bounded line reader and expose torn records.
func (l *Log) readReplayLines(rel string, visit func([]byte) error) (bool, error) {
	path, err := l.files.Path(rel)
	if err != nil {
		return false, err
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	return replayLines(file, visit)
}
func replayLines(file *os.File, visit func([]byte) error) (bool, error) {
	reader := bufio.NewReaderSize(file, 64<<10)
	for {
		line, err := historyLine(reader)
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				if errors.Is(err, io.EOF) {
					return true, nil
				}
				return true, err
			}
			if visitErr := visit(line[:len(line)-1]); visitErr != nil {
				return false, visitErr
			}
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}
