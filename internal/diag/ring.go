package diag

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	CurrentRingCapacity  = 500
	PreviousRingCapacity = 200
	TotalRingCapacity    = CurrentRingCapacity + PreviousRingCapacity
	MaxDiagnosticAttrs   = 24
	MaxDiagnosticValue   = 512
)

// PersonCan is the log attribute holding one plain sentence telling the person
// what to do about a problem. A record without it goes only to the log file.
const PersonCan = "person_can"

// Entry is a bounded, redacted view of a WARN or ERROR record the person must
// see. Seq is internal to current-session badge/cursor tracking; imported rows
// have no persisted seq.
type Entry struct {
	Seq             int64             `json:"-"`
	Time            time.Time         `json:"time"`
	Level           string            `json:"level"`
	Module          string            `json:"module"`
	Message         string            `json:"message"`
	OperationID     string            `json:"operation_id,omitempty"`
	TraceID         string            `json:"trace_id,omitempty"`
	ErrorType       string            `json:"error_type,omitempty"`
	Cause           string            `json:"cause,omitempty"`
	Attrs           map[string]string `json:"attrs"`
	PersonCan       string            `json:"person_can"`
	PreviousSession bool              `json:"previous_session"`
}

// Ring keeps bounded current and previous-session rows while the file sink
// retains its independent, rotated full log.
type Ring struct {
	mu           sync.RWMutex
	current      []Entry
	previous     []Entry
	nextSeq      int64
	rolledOff    uint64
	previousLost uint64
	sink         stateSinkRef
}

func NewRing() *Ring { return &Ring{current: make([]Entry, 0, CurrentRingCapacity)} }

// Add keeps entry as the newest row. Every entry handed here already passed
// the ring handler's person_can rule, so the row is one the person must see.
// The sentence is the row's key: an older row with the same sentence is
// replaced, so one problem is one row however often it is reported.
func (r *Ring) Add(entry Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq++
	entry.Seq = r.nextSeq
	entry.PreviousSession = false
	r.dropSentence(entry.PersonCan)
	if len(r.current) == CurrentRingCapacity {
		copy(r.current, r.current[1:])
		r.current = r.current[:CurrentRingCapacity-1]
		r.rolledOff++
	}
	r.current = append(r.current, entry)
	r.changed()
}

// Snapshot returns newest-first bounded rows and an exact current-session row
// count after afterSeq: every retained row counts, because every row carries
// the sentence telling the person what to do. A zero limit returns counts but
// no rows. newestError is the newest row's sequence, on the same rule.
func (r *Ring) Snapshot(afterSeq int64, limit int) (entries []Entry, newest, newestError int64, errorsAfter int, rolledOff uint64) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	newest, newestError, rolledOff = r.nextSeq, 0, r.rolledOff+r.previousLost
	for _, entry := range r.current {
		newestError = entry.Seq
		if entry.Seq > afterSeq {
			errorsAfter++
		}
	}
	if limit <= 0 {
		return nil, newest, newestError, errorsAfter, rolledOff
	}
	if limit > TotalRingCapacity {
		limit = TotalRingCapacity
	}
	entries = make([]Entry, 0, limit)
	for i := len(r.current) - 1; i >= 0 && len(entries) < limit; i-- {
		if r.current[i].Seq > afterSeq || afterSeq <= 0 {
			entries = append(entries, r.current[i])
		}
	}
	if afterSeq <= 0 {
		for i := len(r.previous) - 1; i >= 0 && len(entries) < limit; i-- {
			entries = append(entries, r.previous[i])
		}
	}
	return entries, newest, newestError, errorsAfter, rolledOff
}

type ringHandler struct {
	ring   *Ring
	attrs  []groupedAttr
	groups []string
}

type groupedAttr struct {
	groups []string
	attr   slog.Attr
}

func NewRingHandler(ring *Ring) slog.Handler {
	if ring == nil {
		ring = NewRing()
	}
	return &ringHandler{ring: ring}
}

func (h *ringHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h *ringHandler) Handle(_ context.Context, record slog.Record) error {
	if record.Level < slog.LevelWarn {
		return nil
	}
	e := Entry{Time: record.Time, Level: "WARN", Message: bound(record.Message, MaxDiagnosticValue), Attrs: map[string]string{}}
	if record.Level >= slog.LevelError {
		e.Level = "ERROR"
	}
	for _, attr := range h.attrs {
		flattenAttr(e.Attrs, attr.groups, attr.attr)
	}
	record.Attrs(func(a slog.Attr) bool {
		flattenAttr(e.Attrs, h.groups, a)
		return true
	})
	// A record is a row only when it tells the person what to do. The sentence
	// is the row's own field, not one of its bounded attributes.
	e.PersonCan = e.Attrs[PersonCan]
	delete(e.Attrs, PersonCan)
	if e.PersonCan == "" {
		return nil
	}
	e.Module = e.Attrs["module"]
	e.OperationID = firstAttr(e.Attrs, "operation_id", "op_id", "command_id")
	e.TraceID = e.Attrs["trace_id"]
	e.ErrorType = firstAttr(e.Attrs, "error_type", "cause_type")
	e.Cause = firstAttr(e.Attrs, "cause", "error", "reason")
	if len(e.Attrs) > MaxDiagnosticAttrs {
		for key := range e.Attrs {
			if !priorityAttr(key) {
				delete(e.Attrs, key)
				if len(e.Attrs) <= MaxDiagnosticAttrs {
					break
				}
			}
		}
	}
	h.ring.Add(e)
	return nil
}

func firstAttr(attrs map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := attrs[key]; value != "" {
			return value
		}
	}
	return ""
}

func (h *ringHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cloned := *h
	boundAttrs := make([]groupedAttr, 0, len(attrs))
	for _, attr := range attrs {
		boundAttrs = append(boundAttrs, groupedAttr{groups: append([]string(nil), h.groups...), attr: attr})
	}
	cloned.attrs = append(append([]groupedAttr(nil), h.attrs...), boundAttrs...)
	return &cloned
}

func (h *ringHandler) WithGroup(name string) slog.Handler {
	cloned := *h
	cloned.groups = append(append([]string(nil), h.groups...), name)
	return &cloned
}

func flattenAttr(dst map[string]string, groups []string, attr slog.Attr) {
	attr.Value = attr.Value.Resolve()
	key := strings.Join(append(append([]string(nil), groups...), attr.Key), ".")
	if attr.Value.Kind() == slog.KindGroup {
		for _, child := range attr.Value.Group() {
			flattenAttr(dst, append(groups, attr.Key), child)
		}
		return
	}
	if attr.Key == "" || attr.Value.Kind() != slog.KindString || sensitiveKey(key) || bodyKey(key) || (len(dst) >= MaxDiagnosticAttrs && !priorityAttr(key)) {
		return
	}
	dst[key] = bound(attr.Value.String(), MaxDiagnosticValue)
}

func sensitiveKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "token") || strings.Contains(k, "secret") || strings.Contains(k, "password") || strings.Contains(k, "authorization") || strings.Contains(k, "api_key") || strings.Contains(k, "credential")
}

func bodyKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "transcript") || strings.Contains(k, "prompt") || strings.Contains(k, "stderr") || strings.Contains(k, "page_body") || strings.Contains(k, "message_body")
}

func priorityAttr(key string) bool {
	switch strings.ToLower(key) {
	case "module", "operation_id", "op_id", "command_id", "trace_id", "error_type", "cause_type", "cause", "error", "reason", PersonCan:
		return true
	default:
		return false
	}
}

func bound(value string, max int) string {
	if len(value) <= max {
		return value
	}
	cut := max
	for cut > 0 && !utf8.ValidString(value[:cut]) {
		cut--
	}
	return value[:cut]
}
