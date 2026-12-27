package diag

import (
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Bounds on one unit event. A unit that records more is still written; the
// excess is counted in the event's dropped field instead.
const (
	maxUnitFields  = 64
	maxUnitCounts  = 32
	maxUnitStages  = 32
	maxKeyBytes    = 64
	maxValueBytes  = 512
	maxDetailBytes = 512
	maxChainLinks  = 8
	maxChainBytes  = 256
	maxIDBytes     = 128
)

type unitStage struct {
	name string
	d    time.Duration
}

type unitCount struct {
	name string
	n    int64
}

// Set records one field. Values are reduced to scalars and string values are
// bounded and redacted when the event is built, so a value whose LogValue or
// String misbehaves cannot fail the event. Setting a key twice keeps the last
// value. A nil unit ignores the call, as do all recording methods.
func (u *Unit) Set(key string, value any) {
	if u == nil || key == "" {
		return
	}
	key = boundText(key, maxKeyBytes)
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := range u.fields {
		if u.fields[i].Key == key {
			u.fields[i].Value = slog.AnyValue(value)
			return
		}
	}
	if len(u.fields) >= maxUnitFields {
		u.dropped++
		return
	}
	u.fields = append(u.fields, slog.Any(key, value))
}

// Count adds delta to the named counter.
func (u *Unit) Count(name string, delta int64) {
	if u == nil || name == "" {
		return
	}
	name = boundText(name, maxKeyBytes)
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := range u.counts {
		if u.counts[i].name == name {
			u.counts[i].n += delta
			return
		}
	}
	if len(u.counts) >= maxUnitCounts {
		u.dropped++
		return
	}
	u.counts = append(u.counts, unitCount{name: name, n: delta})
}

// AddStage adds d to the named stage's time. Repeated stages accumulate.
func (u *Unit) AddStage(name string, d time.Duration) {
	if u == nil || name == "" {
		return
	}
	name = boundText(name, maxKeyBytes)
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := range u.stages {
		if u.stages[i].name == name {
			u.stages[i].d += d
			return
		}
	}
	if len(u.stages) >= maxUnitStages {
		u.dropped++
		return
	}
	u.stages = append(u.stages, unitStage{name: name, d: d})
}

// Stage starts timing the named stage and returns the function that stops it.
// Calling stop more than once records the stage once.
func (u *Unit) Stage(name string) (stop func()) {
	if u == nil {
		return func() {}
	}
	start := time.Now()
	var once sync.Once
	return func() { once.Do(func() { u.AddStage(name, time.Since(start)) }) }
}

// SetOutcome names how the unit ended. Without it End derives one from the
// returned error; a panic always records failed.
func (u *Unit) SetOutcome(o seam.UnitOutcome) {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.outcome = o
	u.mu.Unlock()
}

// SetEffect records whether the unit's outside effect happened. Record it
// after the effect is confirmed, not before it is attempted.
func (u *Unit) SetEffect(e seam.EffectState) {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.effect = e
	u.mu.Unlock()
}

// SetCause records the typed cause. Without it End derives one from the
// returned error when the outcome is not clean.
func (u *Unit) SetCause(c seam.Cause) {
	if u == nil {
		return
	}
	c.Chain = append([]string(nil), c.Chain...)
	u.mu.Lock()
	u.cause, u.causeRef = c, ""
	u.mu.Unlock()
}

// MarkOperatorActionable says this unit's end is one an operator has to act
// on: a refusal because a credential is missing or a policy blocks the route,
// as opposed to a refusal of a malformed request that the caller will fix.
// The event is then written at WARN whatever the log floor and carries
// operator_actionable=true, so it reaches the durable file. It is a row in
// Recent problems only if its log call also carries person_can. MarkDurable
// is the mark for a routine end that belongs in the file only. The mark cannot be taken back.
//
// Without the mark, an end that is not a failure follows the floor at INFO
// only while its effect is known (none, observed or committed). An unknown
// effect is a WARN at every floor, mark or not. An unrecorded effect is none
// for noop, refused and held, so those follow the floor; it is unknown for
// completed, cancelled and superseded, so those are WARN at every floor
// unless the producer records the effect, SetEffect(seam.EffectNone) for a
// cancellation known to have done nothing. An effect set to an unnamed state
// is unknown too. Failed, timeout, partial and unknown outcomes and panics
// are ERROR at every floor and need no mark, except a failure or timeout
// inside a try its owner makes again (unit_retry.go): INFO, or WARN with an
// unknown effect, still written at every floor; a panic or this mark keeps it ERROR.
func (u *Unit) MarkOperatorActionable() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.actionable = true
	u.mu.Unlock()
}

// MarkDurable says this unit's end belongs in the durable log even when it is
// routine: a slow but successful stop whose wait an operator may want later,
// not a problem to raise now. The event is then written whatever the floor,
// at the level it already had (INFO for a routine end), with durable=true.
// Every sink that takes that level writes it: at boot that is the retained
// file and stderr. Recent problems takes a WARN or ERROR only when its
// record carries person_can, so a durable INFO end never becomes a problem
// row and never counts toward the badge. The mark never lowers a level: an end that is already
// WARN or ERROR stays so. Use MarkOperatorActionable instead when the
// operator has to act. The mark cannot be taken back.
func (u *Unit) MarkDurable() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.durable = true
	u.mu.Unlock()
}

// boundText cuts s to at most n bytes without splitting a UTF-8 sequence,
// marking a cut with "…" inside the bound.
func boundText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const mark = "…"
	cut := n - len(mark)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + mark
}

// safeText redacts credentials, then bounds the result. A huge input is first
// cut far past n so redaction cost stays bounded; that cut never leaves a
// partial token (preCut), and a JSON-encoded string it leaves open is
// redacted whole (closeOpenEncodedString), as is one that arrived open.
func safeText(s string, n int) string {
	s = closeOpenEncodedString(preCut(s, 8*n))
	redacted, _ := RedactText(s)
	return boundText(redacted, n)
}

// safeSummaryText is safeText with RedactOperatorSummary in place of
// RedactText, under the same bounds and the same pre-cut guarantees.
func safeSummaryText(s string, n int) string {
	s = closeOpenEncodedString(preCut(s, 8*n))
	redacted, _ := RedactOperatorSummary(s)
	return boundText(redacted, n)
}
