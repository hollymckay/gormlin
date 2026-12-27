//go:build windows || darwin || linux

package cef

// page_input_notice.go -- the person's own click or key in a page an agent
// drives (gormlin_bugs:368). The OS-level input route already sees these
// events on all three systems; until now they were only counted in the
// input-route receipts. Here they become a notice the browser wiring can act
// on: the agent's next action learns the page moved under it
// (operator_took_over) instead of acting on what it no longer sees.
//
// The notice is taken in (*inputTracer).dequeued, the one point every native
// input event reaches before Gormlin hands it to CEF/Chromium -- mouse and key
// events alike, and whether or not the per-event receipts are selected. (The
// selection in input_trace_log.go decides only what is written down, never
// whether dequeued runs.)
//
// A wheel is not a notice: the person may scroll and read along in a page an
// agent drives without taking it over.

import (
	"sync"
	"sync/atomic"
)

// PageInputKind names what the person did in the page. The two words are also
// the control name the ownership mark carries ("page click", "page key") once
// the underscores are read as spaces (internal/tools/browser/operator_took_over.go).
type PageInputKind string

const (
	PageInputClick PageInputKind = "click"
	PageInputKey   PageInputKind = "key"
)

// PageInput is one click or key the person made in a page.
type PageInput struct {
	Handle Handle
	Kind   PageInputKind
}

// pageInputRole is the "page" target role (input_trace.go), the only role a
// notice is taken for: the shell, another window and an unresolved Gormlin
// window are not a page an agent can drive.
const pageInputRole = 2

const (
	// pageInputNoticeCap bounds the notices waiting for the drain goroutine.
	// A page notice is a nudge, not a journal: a full bound means nobody is
	// draining the notices, and dropping is the safe answer (see notePageInput).
	pageInputNoticeCap = 16
)

type pageInputObserverFunc struct{ fn func(PageInput) }

var (
	// pageInputNotices carries notices off the UI thread that dequeued runs on.
	pageInputNotices = make(chan PageInput, pageInputNoticeCap)
	// pageInputObserver is the registered observer; nil means nobody is
	// listening and notePageInput does no work at all.
	pageInputObserver atomic.Pointer[pageInputObserverFunc]
	// pageInputDrain starts the one drain goroutine on the first observer.
	pageInputDrain sync.Once
)

// SetPageInputObserver registers fn to receive the person's own click or key in
// a page, or clears it with nil. Any thread. fn runs on the notice goroutine,
// never on the thread that dequeued the event, so it may block on its own
// locks. The observer outlives a single call and is replaced whole, never
// called concurrently with itself.
func SetPageInputObserver(fn func(PageInput)) {
	if fn == nil {
		pageInputObserver.Store(nil)
		return
	}
	pageInputObserver.Store(&pageInputObserverFunc{fn: fn})
	pageInputDrain.Do(func() { go drainPageInputs() })
}

// drainPageInputs delivers notices until the process ends, like the
// input-route log goroutine: it holds no CEF state and stops nothing on close.
func drainPageInputs() {
	for in := range pageInputNotices {
		if o := pageInputObserver.Load(); o != nil {
			o.fn(in)
		}
	}
}

// notePageInput takes the person's click or key in a page, if there is anyone
// to tell. UI thread, on the dequeue path: it never blocks. A full channel
// drops the notice silently -- an earlier notice for the same page is already
// in it, and one mark per page is all the agent's next call reads.
func notePageInput(kind inputKind, target inputTarget) {
	if pageInputObserver.Load() == nil || target.role != pageInputRole {
		return
	}
	var taken PageInputKind
	switch kind {
	case inputMouseDown:
		taken = PageInputClick
	case inputKeyDown:
		taken = PageInputKey
	default:
		return // a button or key release, or a wheel
	}
	select {
	case pageInputNotices <- PageInput{Handle: Handle(target.handle), Kind: taken}:
	default:
	}
}
