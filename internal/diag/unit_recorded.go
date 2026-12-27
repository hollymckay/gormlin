package diag

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A failure pages once, by identity. A unit whose written event records a
// failure (a must-record end with a cause) hands out a CauseRef for that
// event (FailureRef). A parent that ends because of that failure says so
// with SetCauseFrom(ref), taking the child's cause, or LinkCause(ref),
// keeping its own: when the parent's event is WARN or above, it keeps its
// outcome and its level and names the child's event as cause_event_id. Every
// sink still gets the parent's full event. Recent problems shows a row only
// for a record that carries person_can, and one sentence is one row.
//
// Nothing is folded by value: a parent that sets a cause with SetCause, even
// one equal to a child's, names no event and pages on its own, so a separate
// failure that happens to carry the same (redacted) text is never hidden. A
// later SetCause drops the reference, and so does a ref from another trace.
// A grandparent given its child's ref names the event that is still a row,
// never the child's folded one.

// KeyCauseEventID is the unit event key naming the event that already
// recorded this event's cause.
const KeyCauseEventID = "cause_event_id"

// CauseRef names a written unit event that recorded a failure: the event's
// identity and the cause it wrote. Its zero value names nothing.
type CauseRef struct {
	eventID string
	traceID string
	cause   seam.Cause
}

// IsZero reports whether r names no event.
func (r CauseRef) IsZero() bool { return r.eventID == "" }

// Cause is the cause the named event wrote.
func (r CauseRef) Cause() seam.Cause {
	c := r.cause
	c.Chain = append([]string(nil), c.Chain...)
	return c
}

// FailureRef is the reference to u's event, once u has ended and its event
// was written as a failure an operator sees (must-record, with a cause).
// Before that, or for any other end, it is the zero CauseRef.
func (u *Unit) FailureRef() CauseRef {
	if u == nil {
		return CauseRef{}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.written
}

// SetCauseFrom sets u's cause to the failure ref names and records that it
// is that failure. When u's event is one an operator sees (WARN or above),
// it names ref's event as cause_event_id. A zero ref changes nothing. A ref
// from another trace sets the cause but names no event, so u pages on its own.
func (u *Unit) SetCauseFrom(ref CauseRef) {
	if u == nil || ref.IsZero() {
		return
	}
	c := ref.Cause()
	u.mu.Lock()
	u.cause, u.causeRef = c, ""
	if ref.traceID == u.traceID {
		u.causeRef = ref.eventID
	}
	u.mu.Unlock()
}

// LinkCause records that u's end comes from the same cause as the event ref
// names, and keeps u's own cause: when u's event is WARN or above (such as a
// retry owner superseded with its send unknown), it names ref's event as
// cause_event_id. Call it after SetCause, which drops the link. A zero ref,
// or one from another trace, changes nothing and u pages on its own.
func (u *Unit) LinkCause(ref CauseRef) {
	if u == nil || ref.IsZero() || ref.traceID != u.traceID {
		return
	}
	u.mu.Lock()
	u.causeRef = ref.eventID
	u.mu.Unlock()
}

// noteWritten keeps the reference to ev, just written.
func (u *Unit) noteWritten(ev UnitEvent) {
	if !ev.MustRecord || ev.Cause.IsZero() || ev.EventID == "" {
		return
	}
	id := ev.CauseEventID // a folded event points at the row that stays
	if id == "" {
		id = ev.EventID
	}
	ref := CauseRef{eventID: id, traceID: ev.TraceID, cause: ev.Cause}
	ref.cause.Chain = append([]string(nil), ev.Cause.Chain...)
	u.mu.Lock()
	u.written = ref
	u.mu.Unlock()
}

// causeEventFor is the event u's cause came from (SetCauseFrom, LinkCause),
// when u's event is written at WARN or above: a row an operator would see,
// whatever its outcome (failed, partial, timeout, or superseded or cancelled
// with its effect unknown). Below WARN the event is no row, so it names none.
func causeEventFor(level slog.Level, ref string) string {
	if level < slog.LevelWarn {
		return ""
	}
	return ref
}
