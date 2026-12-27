//go:build windows || darwin || linux

package cef

// input_trace.go -- the platform-neutral half of the input-route receipts
// (gormlin_bugs:123). Each platform reports a native mouse button, key or
// wheel event where Gormlin's own loop takes it from the OS (dequeued), where
// that loop has handed it to CEF/Chromium (handed), and every CEF work run
// (shim_do_work) around it. One correlation id follows the event from OS
// dequeue to the end of the first CEF work run that began after the handoff.
// The watchdog and every log line live in input_trace_log.go, off the owner
// thread, so a noisy log never slows input.
//
// Platform points (the only callers):
//   Windows: nativePump.drain (PeekMessage .. DispatchMessage), pump.fire.
//   macOS:   shim_mac_pump_events (nextEventMatchingMask .. sendEvent:), pump.fire.
//   Linux:   the XInput2 raw-event observer polled by the main loop (Chromium
//            reads its own X connection inside the next glib/CEF turn), pump.fire.

import (
	"sync"
	"sync/atomic"
	"time"
)

type inputKind uint8

const (
	inputMouseDown inputKind = iota + 1
	inputMouseUp
	inputKeyDown
	inputKeyUp
	inputWheel
	inputKinds // count; not a kind
)

var inputKindNames = [inputKinds]string{"unknown", "mouse_down", "mouse_up", "key_down", "key_up", "wheel"}

// Target roles, shared with the C/ObjC reporters: 0 none, 1 shell, 2 page,
// 3 another window, 4 a Gormlin top-level whose page was not resolved.
var inputRoleNames = [...]string{"none", "shell", "page", "other", "gormlin_window"}

type inputTarget struct {
	role   uint8
	handle int32
	native uint64 // HWND, NSWindow number or X window id
}

type inputRecord struct {
	id       uint64
	kind     inputKind
	target   inputTarget
	osQueue  time.Duration // OS event time -> dequeue; -1 when not measured
	dequeued time.Time
	handed   time.Time
	// handedAfter is the CEF work-run count when the event was handed; the
	// first run numbered above it completes the record.
	handedAfter uint64
	warned      bool
}

const (
	inputStuckAfter    = 2 * time.Second  // delivered and no CEF work: WARN
	inputIntervalEvery = 10 * time.Second // INFO aggregate cadence
	inputWatchTick     = 250 * time.Millisecond
	inputPendingCap    = 256 // records beyond this are counted, not tracked
	inputNotesCap      = 256 // receipts waiting for the log goroutine
)

type inputStats struct {
	workRuns                                      int64
	workTotal, workMax, workGapMax                time.Duration
	inputs                                        [inputKinds]int64
	completed, stuck, suppressed, overflow, drops int64
	maxTotal, maxOSQueue, maxDispatch, maxAwait   time.Duration
}

type inputTracer struct {
	seq                             atomic.Uint64
	schedCalls, schedNow, schedIdle atomic.Int64 // schedIdle: CEF's INT_MAX idle request
	debug                           atomic.Bool  // refreshed by the log goroutine
	notes                           chan inputNote
	start                           sync.Once

	mu          sync.Mutex
	pending     []*inputRecord
	workBegins  uint64
	workDepth   int
	workStarted time.Time
	lastWorkEnd time.Time
	lastWarn    time.Time
	st          inputStats
}

var inputTrace = &inputTracer{notes: make(chan inputNote, inputNotesCap)}

// scheduled counts one on_schedule_message_pump_work callback. Any thread.
func (t *inputTracer) scheduled(delayMS int64) {
	t.ensureStarted("cef_schedule")
	t.schedCalls.Add(1)
	switch {
	case delayMS <= 0:
		t.schedNow.Add(1)
	case delayMS == 1<<31-1:
		t.schedIdle.Add(1)
	}
}

// dequeued opens a record for one native input event and returns its
// correlation id, or 0 when the pending table is full. Owner thread. It is
// also where the person's own click or key in a page is noticed, before
// anything is written down (page_input_notice.go).
func (t *inputTracer) dequeued(now time.Time, kind inputKind, osQueue time.Duration, target inputTarget) uint64 {
	notePageInput(kind, target)
	t.ensureStarted("native_input")
	if kind == 0 || kind >= inputKinds {
		kind = 0
	}
	id := t.seq.Add(1)
	rec := &inputRecord{id: id, kind: kind, target: target, osQueue: osQueue, dequeued: now}
	t.mu.Lock()
	t.st.inputs[kind]++
	t.st.maxOSQueue = max(t.st.maxOSQueue, osQueue)
	if len(t.pending) >= inputPendingCap {
		t.st.overflow++
		t.mu.Unlock()
		return 0
	}
	t.pending = append(t.pending, rec)
	t.mu.Unlock()
	if osQueue > inputStuckAfter {
		// The owner loop could not dequeue it in time: report that at once.
		t.note(inputNote{kind: noteLateDequeue, rec: *rec})
	}
	return id
}

// handed marks one record as delivered to CEF/Chromium. Owner thread.
func (t *inputTracer) handed(now time.Time, id uint64) {
	if id == 0 {
		return
	}
	t.mu.Lock()
	for i := len(t.pending) - 1; i >= 0; i-- {
		if rec := t.pending[i]; rec.id == id {
			t.markHanded(rec, now)
			break
		}
	}
	t.mu.Unlock()
}

// handAll marks every record not yet handed (Linux: Chromium reads its own
// copy of the X event in the turn that follows). Owner thread.
func (t *inputTracer) handAll(now time.Time) {
	t.mu.Lock()
	for _, rec := range t.pending {
		if rec.handed.IsZero() {
			t.markHanded(rec, now)
		}
	}
	t.mu.Unlock()
}

func (t *inputTracer) markHanded(rec *inputRecord, now time.Time) {
	rec.handed = now
	rec.handedAfter = t.workBegins
	t.st.maxDispatch = max(t.st.maxDispatch, now.Sub(rec.dequeued))
}

// workBegin is called immediately before shim_do_work; it returns the run's
// number for workEnd. Owner thread.
func (t *inputTracer) workBegin(now time.Time) uint64 {
	t.mu.Lock()
	t.workBegins++
	run := t.workBegins
	if t.workDepth == 0 {
		t.workStarted = now
		if !t.lastWorkEnd.IsZero() {
			t.st.workGapMax = max(t.st.workGapMax, now.Sub(t.lastWorkEnd))
		}
	}
	t.workDepth++
	t.mu.Unlock()
	return run
}

// workEnd closes run and completes every record handed before it began.
func (t *inputTracer) workEnd(now time.Time, run uint64) {
	debug := t.debug.Load()
	var notes [8]inputNote
	queued := notes[:0]
	recovered := inputNote{kind: noteRecovered}
	t.mu.Lock()
	if t.workDepth > 0 {
		t.workDepth--
	}
	started := t.workStarted
	if t.workDepth == 0 {
		work := now.Sub(started)
		t.st.workRuns++
		t.st.workTotal += work
		t.st.workMax = max(t.st.workMax, work)
		t.lastWorkEnd = now
	}
	kept := t.pending[:0]
	for _, rec := range t.pending {
		if rec.handed.IsZero() || rec.handedAfter >= run {
			kept = append(kept, rec)
			continue
		}
		t.st.completed++
		total := now.Sub(rec.dequeued) + max(rec.osQueue, 0)
		t.st.maxTotal = max(t.st.maxTotal, total)
		t.st.maxAwait = max(t.st.maxAwait, started.Sub(rec.handed))
		if rec.warned {
			if recovered.count == 0 {
				recovered.rec = *rec
			}
			recovered.count++
		}
		if debug {
			n := inputNote{kind: noteReceipt, rec: *rec, workStart: started, workEnd: now}
			if len(queued) < cap(queued) {
				queued = append(queued, n)
			} else {
				t.st.drops++
			}
		}
	}
	clear(t.pending[len(kept):])
	t.pending = kept
	t.mu.Unlock()
	for _, n := range queued {
		t.note(n)
	}
	if recovered.count > 0 {
		recovered.workEnd = now
		t.note(recovered)
	}
}

// note hands a receipt to the log goroutine without ever blocking.
func (t *inputTracer) note(n inputNote) {
	select {
	case t.notes <- n:
	default:
		t.mu.Lock()
		t.st.drops++
		t.mu.Unlock()
	}
}

// inputStage names where a pending record is waiting. Caller holds mu.
func (t *inputTracer) stageOf(rec *inputRecord) string {
	switch {
	case rec.handed.IsZero():
		return "os_dispatch" // DispatchMessage / sendEvent: has not returned
	case t.workBegins == rec.handedAfter:
		return "awaiting_cef_work" // handed; no CEF work run has begun since
	default:
		return "cef_work_running" // a run began after the handoff and has not returned
	}
}

// stuckSince is when a pending record's current wait began. An event still
// being dispatched counts from the last CEF work that finished during the
// dispatch, so a modal or tracking loop that keeps servicing CEF is not a stall.
func (t *inputTracer) stuckSince(rec *inputRecord) time.Time {
	if rec.handed.IsZero() {
		if t.lastWorkEnd.After(rec.dequeued) {
			return t.lastWorkEnd
		}
		return rec.dequeued
	}
	return rec.handed
}
