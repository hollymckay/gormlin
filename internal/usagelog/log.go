package usagelog

import (
	"context"
	"encoding/json"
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

// maxHeldLines bounds the lines kept in memory after their month file refused
// them. At the bound the oldest is dropped with its own ERROR, so a file someone
// holds open for good costs memory, never the process.
const maxHeldLines = 64

// Log appends lines to the month file of their time and replays them at boot.
type Log struct {
	// RequestMu serializes changes to the request book, including the
	// publication of a held request by a different writer. Take before mu.
	RequestMu sync.Mutex
	files     *filestore.Store
	log       *slog.Logger
	mu        sync.Mutex
	// held are lines whose month file refused the append even after
	// filestore's bounded sharing retry. Every later Append retries them, in
	// arrival order, before writing its own line; WriteHeldAtExit is their
	// last chance.
	held []heldLine
	days map[string]DaySums
}

// heldLine is a line the month file would not take, when it started waiting and
// the cause that kept it.
type heldLine struct {
	line      Line
	at        time.Time
	cause     string
	uncertain bool
	publish   func(filestore.LinePosition)
}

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
	return &Log{files: files, log: log, days: map[string]DaySums{}}
}

// Path is the data-root-relative file a line at time at belongs to.
func Path(at time.Time) string { return "usage/" + at.UTC().Format("2006-01") + ".jsonl" }

// Append writes one line. The caller names the line's time in line.At.
//
// It reports whether the line reached its month file now. A line that file
// refuses after filestore's bounded retry is held in memory and retried before
// every later Append, so a finished turn is never failed by the bookkeeping
// (gormlin_bugs:434); written is false and err is nil then, and the held line is
// recorded once here with its identity. An err means the line could not even be
// held.
func (l *Log) Append(line Line) (written bool, err error) {
	l.RequestMu.Lock()
	defer l.RequestMu.Unlock()
	return l.AppendLocated(line, nil)
}

// AppendLocated requires RequestMu. Publish under the append lock, before any other writer can retry this
// line. Zero length means held; a later confirmation publishes its address.
func (l *Log) AppendLocated(line Line, publish func(filestore.LinePosition)) (bool, error) {
	if line.At.IsZero() {
		return false, fmt.Errorf("usage line of kind %q has no time", line.Kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.held) > 0 {
		if err := l.flushHeld(); err != nil {
			l.hold(line, err, false, publish)
			return false, nil
		}
	}
	path := Path(line.At)
	pos, err := l.appendLine(path, line)
	if err != nil {
		var uncertain *filestore.AppendUncertainError
		l.hold(line, err, errors.As(err, &uncertain), publish)
		return false, nil
	}
	if publish != nil {
		publish(pos)
	}
	l.log.Debug("usage: line appended", "module", "usage", "path", path, "kind", line.Kind, "decision", "written")
	return true, nil
}

// AppendRequired is for operator-entered evidence: it succeeds only when the
// exact line is present and never puts a refused line in the held queue.
func (l *Log) AppendRequired(line Line) error {
	l.RequestMu.Lock()
	defer l.RequestMu.Unlock()
	if line.At.IsZero() {
		return fmt.Errorf("usage line of kind %q has no time", line.Kind)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	path := Path(line.At)
	if len(l.held) > 0 {
		if err := l.flushHeld(); err != nil {
			return l.refuseRequired(line, path, err, false)
		}
	}
	_, err := l.appendLine(path, line)
	if err != nil {
		delete(l.days, path)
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
	months, err := l.files.List("usage", ".jsonl")
	if err != nil {
		return Line{}, false, err
	}
	for _, month := range months {
		var found Line
		err := l.files.ReadJSONL("usage/"+month, func(raw []byte) error {
			var line Line
			if err := json.Unmarshal(raw, &line); err != nil {
				return err
			}
			if line.Kind == KindCharge && line.Charge != nil && string(line.Charge.CommandID) == commandID {
				found = line
			}
			return nil
		})
		if err != nil {
			return Line{}, false, err
		}
		if found.Charge != nil {
			return found, true, nil
		}
	}
	return Line{}, false, nil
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

// hold keeps a refused line for the next Append and records the loss: which line,
// whose it was, and that it is lost if the process exits before a later write
// takes it.
func (l *Log) hold(line Line, cause error, uncertain bool, publish func(filestore.LinePosition)) {
	if publish != nil {
		publish(filestore.LinePosition{})
	}
	a := line.identity()
	// A definite refusal left nothing in the month file; an uncertain one may have
	// landed, so it is neither reported as not written nor as lost on exit.
	decision := "not_written"
	effect := "this usage line may or may not be in the month file; it is held in memory and retried before the next usage write or at shutdown, and lost if Gormlin exits first"
	if uncertain {
		decision = "uncertain"
		effect = "this usage line may or may not be in the month file; it is held in memory and checked against the file before the next usage write or at shutdown, and if Gormlin exits first it stays unconfirmed"
	}
	fields := []any{"module", "usage", "path", Path(line.At), "kind", line.Kind, "decision", decision}
	fields = append(fields, a.fields()...)
	fields = append(fields, "held_lines", len(l.held)+1, "retry", "before the next usage write",
		"effect", effect, "cause", cause.Error())
	if len(l.held) >= maxHeldLines {
		dropped := l.held[0]
		droppedFields := []any{"module", "usage", "path", Path(dropped.line.At), "kind", dropped.line.Kind, "bound", maxHeldLines}
		droppedFields = append(droppedFields, dropped.line.identity().fields()...)
		if dropped.uncertain {
			pos, checkErr := l.files.FindJSONL(Path(dropped.line.At), dropped.line)
			if checkErr == nil && pos.Length > 0 {
				if dropped.publish != nil {
					dropped.publish(pos)
				}
				l.dropHeld()
				droppedFields = append(droppedFields, "effect", "this usage line is already in history", "decision", "already_present", "cause", dropped.cause)
				l.log.Info("usage: uncertain held line reached bound", droppedFields...)
			} else if checkErr != nil {
				l.dropHeld()
				droppedFields = append(droppedFields, "effect", "this usage line may or may not be in history", "decision", "uncertain", "cause", dropped.cause, "check_cause", checkErr.Error())
				l.log.Error("usage: uncertain held line reached bound", droppedFields...)
			} else {
				l.dropHeld()
				droppedFields = append(droppedFields, "effect", "this usage line is lost from history", "decision", "lost", "cause", dropped.cause)
				l.log.Error("usage: append failed and the held lines reached their bound", droppedFields...)
			}
		} else {
			l.dropHeld()
			droppedFields = append(droppedFields, "effect", "this usage line is lost from history", "decision", "lost", "cause", dropped.cause)
			l.log.Error("usage: append failed and the held lines reached their bound", droppedFields...)
		}
	}
	l.held = append(l.held, heldLine{line: line, publish: publish, at: time.Now(), cause: cause.Error(), uncertain: uncertain})
	l.log.Error("usage: append failed", fields...)
}

func (l *Log) dropHeld() {
	l.held[0] = heldLine{}
	l.held = l.held[1:]
}

// flushHeld writes the held lines in the order they arrived. The first line that
// cannot be written stops the flush and the rest stay held, so the month file
// never receives a later line ahead of an earlier one.
func (l *Log) flushHeld() error {
	for len(l.held) > 0 {
		uncertain, err := l.writeHeld(l.held[0])
		if err != nil {
			l.held[0].uncertain = uncertain
			return err
		}
		l.dropHeld()
	}
	return nil
}

// WriteHeldAtExit is flushHeld once more before the process ends. It waits no
// longer than bound, also for another write that has the log; its error is then
// context.DeadlineExceeded and that write is still running.
func (l *Log) WriteHeldAtExit(bound time.Duration) error {
	done := make(chan error, 1)
	go func() {
		l.RequestMu.Lock()
		defer l.RequestMu.Unlock()
		l.mu.Lock()
		defer l.mu.Unlock()
		done <- l.flushHeld()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(bound):
		return fmt.Errorf("a usage write was still running after %s: %w", bound, context.DeadlineExceeded)
	}
}

// writeHeld writes one held line, or finds that it already landed. uncertain
// says whether a line it could not write may be in the month file anyway.
func (l *Log) writeHeld(held heldLine) (uncertain bool, err error) {
	path := Path(held.line.At)
	if held.uncertain {
		pos, err := l.files.FindJSONL(path, held.line)
		if err != nil {
			return true, err
		}
		if pos.Length > 0 {
			l.appended(path, held.line, pos.Offset)
			if held.publish != nil {
				held.publish(pos)
			}
			fields := []any{"module", "usage", "path", path, "kind", held.line.Kind, "decision", "already_present", "cause", held.cause}
			l.log.Info("usage: uncertain held line already present", append(fields, held.line.identity().fields()...)...)
			return false, nil
		}
	}
	pos, err := l.appendLine(path, held.line)
	if err != nil {
		var landed *filestore.AppendUncertainError
		return errors.As(err, &landed), err
	}
	if held.publish != nil {
		held.publish(pos)
	}
	fields := []any{"module", "usage", "path", path, "kind", held.line.Kind, "decision", "written",
		"outcome", "previously held line written", "held_ms", time.Since(held.at).Milliseconds(), "held_cause", held.cause}
	l.log.Info("usage: held line appended", append(fields, held.line.identity().fields()...)...)
	return false, nil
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
	if l.Request == nil {
		return lineIdentity{}
	}
	return lineIdentity{attempt: string(l.Attempt), operation: string(l.Operation)}
}

// One write path for settlement, required evidence and retry after a hold.
func (l *Log) appendLine(path string, line Line) (filestore.LinePosition, error) {
	if d, ok := l.days[path]; ok && !l.current(path, d.info) {
		delete(l.days, path)
		l.log.Warn("usage: invalidating changed month before append", "path", path)
	}
	pos, err := l.files.AppendLocated(path, line)
	if err == nil {
		l.appended(path, line, pos.Offset)
	}
	return pos, err
}
