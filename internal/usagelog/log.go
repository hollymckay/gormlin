package usagelog

// log.go covers usage log appends.

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// ReplayMonths bounds how many month files are read at startup (the newest
// are kept). Older months stay on disk untouched; the replay says so.
const ReplayMonths = 24

const maxHeldLines = 64

const heldDir = "usage/held"

// Log serializes the month files and their durable retry queue.
type Log struct {
	files *filestore.Store
	log   *slog.Logger
	mu    sync.Mutex
	held  []string // Sorted filenames refreshed under mu before each drain.
}

// StagingError means the request cannot be acknowledged against durable history.
type StagingError struct {
	Path     string
	Identity string
	Cause    error
}

func (e *StagingError) Error() string {
	return fmt.Sprintf("usage log %s %s: line not saved; spend counts until the next start; restore write access to %s: %v", e.Path, e.Identity, heldDir, e.Cause)
}

func (e *StagingError) Unwrap() error { return e.Cause }

// RequiredAppendError is a refused operator append with its durability state.
type RequiredAppendError struct {
	Path          string
	Cause         error
	MayHaveLanded bool
}

func (e *RequiredAppendError) Error() string { return fmt.Sprintf("usage log %s: %v", e.Path, e.Cause) }

func (e *RequiredAppendError) Unwrap() error { return e.Cause }

func New(files *filestore.Store, log *slog.Logger) *Log {
	if log == nil {
		log = slog.Default()
	}
	return &Log{files: files, log: log}
}

// Path is the data-root-relative file a line at time at belongs to.
func Path(at time.Time) string { return "usage/" + at.UTC().Format("2006-01") + ".jsonl" }

// Append reports false without error only after staging the line for replay.
func (l *Log) Append(line Line) (written bool, err error) {
	if line.At.IsZero() {
		return false, fmt.Errorf("usage line of kind %q has no time", line.Kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.flushHeld(); err != nil {
		if l.held == nil {
			return false, l.gap(line, err)
		}
		return false, l.hold(line, err, false)
	}
	path := Path(line.At)
	if err := l.files.AppendJSONL(path, line); err != nil {
		var uncertain *filestore.AppendUncertainError
		return false, l.hold(line, err, errors.As(err, &uncertain))
	}
	l.log.Debug("usage: line appended", "module", "usage", "path", path, "kind", line.Kind, "decision", "written")
	return true, nil
}

// AppendRequired is for operator-entered evidence: it succeeds only when the
// exact line is present and never puts a refused line in the held queue.
func (l *Log) AppendRequired(line Line) error {
	if line.At.IsZero() {
		return fmt.Errorf("usage line of kind %q has no time", line.Kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	path := Path(line.At)
	if err := l.flushHeld(); err != nil {
		return l.refuseRequired(line, path, err, false)
	}
	if err := l.files.AppendJSONL(path, line); err != nil {
		var uncertain *filestore.AppendUncertainError
		if errors.As(err, &uncertain) {
			found, checkErr := l.files.ContainsJSONL(path, line)
			if checkErr == nil && found {
				l.log.Info("usage: uncertain required line found", "module", "usage", "path", path, "kind", line.Kind, "decision", "written", "cause", err.Error())
				return nil
			}
			if checkErr != nil {
				err = fmt.Errorf("%w; reconcile uncertain append: %v", err, checkErr)
			}
		}
		return l.refuseRequired(line, path, err, errors.As(err, new(*filestore.AppendUncertainError)))
	}
	l.log.Debug("usage: line appended", "module", "usage", "path", path, "kind", line.Kind, "decision", "written")
	return nil
}

// FindChargeCommandID searches month files for the durable result of an
// operator command. A read failure is returned so callers never append when
// idempotency could not be established.
func (l *Log) FindChargeCommandID(commandID string) (Line, bool, error) {
	var found Line
	err := l.scanCharges(func(line Line) {
		if found.Charge == nil && string(line.Charge.CommandID) == commandID {
			found = line
		}
	})
	if err != nil {
		return Line{}, false, err
	}
	return found, found.Charge != nil, nil
}

func (l *Log) refuseRequired(line Line, path string, cause error, uncertain bool) error {
	fields := []any{"module", "usage", "path", path, "kind", line.Kind, "decision", "refused", "cause", cause.Error(), "receipt", true}
	fields = append(fields, line.identity().fields()...)
	l.log.Error("usage: required append failed", fields...)
	return &RequiredAppendError{Path: path, Cause: cause, MayHaveLanded: uncertain}
}

// RefuseRequired records a required append that was refused before AppendRequired
// could reach its write path, such as an idempotency lookup read failure.
func (l *Log) RefuseRequired(line Line, cause error, uncertain bool) error {
	if line.At.IsZero() {
		return fmt.Errorf("usage line of kind %q has no time", line.Kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refuseRequired(line, Path(line.At), cause, uncertain)
}

func (l *Log) gap(line Line, cause error) error {
	id := line.identity().fields()
	fields := []any{"module", "usage", "path", Path(line.At), "kind", line.Kind, "cause", cause.Error(), "effect", "this usage line was not saved; the request's outcome stands but its usage is missing from history"}
	l.log.Error("usage: staging failed", append(fields, id...)...)
	return &StagingError{Path: Path(line.At), Identity: fmt.Sprint(id), Cause: cause}
}

// lineIdentity names the record a log line is about, so an operator can tell
// which request lost its line without reading the file.
type lineIdentity struct {
	attempt   string
	operation string
	commandID string
	reportID  string
}

func (i lineIdentity) fields() []any {
	if i.commandID != "" {
		return []any{"command_id", i.commandID}
	}
	if i.reportID != "" {
		return []any{"report_id", i.reportID}
	}
	if i.attempt == "" && i.operation == "" {
		return nil
	}
	return []any{"attempt_id", i.attempt, "operation_id", i.operation}
}

func (l Line) identity() lineIdentity {
	if l.Kind == KindCharge && l.Charge != nil {
		return lineIdentity{commandID: string(l.Charge.CommandID)}
	}
	if l.Kind == KindBilling && l.Billing != nil {
		return lineIdentity{reportID: string(l.Billing.ID)}
	}
	if l.Kind == KindObservation && l.Late != nil {
		return lineIdentity{attempt: string(l.Late.Attempt), operation: string(l.Late.Operation)}
	}
	if l.Request == nil {
		return lineIdentity{}
	}
	return lineIdentity{attempt: string(l.Attempt), operation: string(l.Operation)}
}
