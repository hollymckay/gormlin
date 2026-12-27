package usagelog

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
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

func validateReplay(line Line) error {
	switch line.Kind {
	case "":
		return errors.New("line kind is missing")
	case KindRequest:
		if line.Request == nil || line.Attempt == "" || line.Conversation == "" || line.Finished == nil || line.Finished.IsZero() {
			return errors.New("request lacks finalized accounting identity or time")
		}
	case KindObservation:
		o := line.Late
		if o == nil || o.Attempt == "" || o.Operation == "" || o.Event == "" || o.Observation.ObservedAt.IsZero() || o.Observation.Source == "" {
			return errors.New("observation lacks identity, source or time")
		}
	}
	return nil
}

// ReplayWithCoverage calls visit in file order for readable, meaningful lines.
// Missing counters are valid unavailable evidence; an unidentifiable or
// unfinished request cannot reconstruct finalized accounting and is a gap.
func (l *Log) ReplayWithCoverage(visit func(Line)) ReplayCoverage {
	l.mu.Lock()
	defer l.mu.Unlock()
	coverage := ReplayCoverage{Complete: true, ReplayMonths: ReplayMonths}
	if err := l.flushHeld(); err != nil {
		if l.held == nil {
			coverage.Complete, coverage.ListingFailed = false, true
		}
		l.log.Warn("usage: staged drain stopped", "path", heldDir, "cause", err.Error())
	}
	// Match against lines actually visited, even if a separate reconciliation read failed.
	pending := make(map[[32]byte]bool, len(l.held))
	keys := make(map[string][32]byte, len(l.held))
	for _, name := range l.held {
		line, err := l.readHeld(name)
		var raw []byte
		if err == nil {
			raw, err = json.Marshal(line)
		}
		if err != nil {
			coverage.UnreadableLines++
			l.log.Warn("usage: staged line unreadable", "path", heldDir+"/"+name, "cause", err.Error())
			continue
		}
		keys[name] = sha256.Sum256(raw)
		pending[keys[name]] = true
	}
	names, err := l.files.List("usage", ".jsonl")
	if err != nil {
		coverage.Complete, coverage.ListingFailed = false, true
		l.log.Error("usage: month files unreadable", "effect", "month history is unavailable", "module", "usage", "path", "usage", "decision", "skipped", "cause", err.Error())
		names = nil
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
		path := "usage/" + name
		count, bad := 0, 0
		torn, err := l.readReplayLines(path, func(raw []byte) error {
			var line Line
			cause := ""
			if err := json.Unmarshal(raw, &line); err != nil {
				cause = err.Error()
			} else if err := validateReplay(line); err != nil {
				cause = err.Error()
			}
			if cause != "" {
				bad++
				l.log.Warn("usage: line unreadable", "module", "usage", "path", path, "decision", "skipped", "cause", cause)
				return nil
			}
			if len(pending) > 0 {
				delete(pending, sha256.Sum256(raw))
			}
			count++
			visit(line)
			return nil
		})
		if torn != nil {
			bad++
			l.log.Warn("usage: torn replay line skipped", "module", "usage", "path", path, "effect", "session history is incomplete")
		}
		coverage.UnreadableLines += bad
		if err != nil {
			coverage.UnreadableFiles++
			l.log.Error("usage: month file unreadable", "module", "usage", "path", path, "decision", "stopped_file", "cause", err.Error())
		}
		l.log.Info("usage: month replayed", "module", "usage", "path", path, "lines", count, "skipped", bad)
	}
	for _, name := range l.held {
		if key, ok := keys[name]; !ok || !pending[key] {
			continue
		}
		line, err := l.readHeld(name)
		if err != nil {
			coverage.UnreadableLines++
			l.log.Warn("usage: staged line unreadable", "path", heldDir+"/"+name, "cause", err.Error())
			continue
		}
		visit(line)
	}
	coverage.Complete = coverage.Complete && coverage.UnreadableFiles == 0 && coverage.UnreadableLines == 0
	return coverage
}

// Unlike a missing graph month, a listed replay file disappearing is a read
// failure. Reuse the usage log's bounded line reader and expose torn records.
func (l *Log) readReplayLines(rel string, visit func([]byte) error) ([]byte, error) {
	path, err := l.files.Path(rel)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64<<10)
	for {
		line, err := historyLine(reader)
		if len(line) > 0 {
			if line[len(line)-1] != '\n' {
				if errors.Is(err, io.EOF) {
					return line, nil
				}
				return line, err
			}
			if visitErr := visit(line[:len(line)-1]); visitErr != nil {
				return nil, visitErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
