// Gormlin-native; nothing ported.
//
// browser_takeover_input.go turns a message and a viewer claim, from any
// transport, into native input on the parked tab's windowless browser. Nothing
// here logs and every answer is fixed, because a message can carry typed text.
package main

// browser_takeover_input.go covers operator input dispatch.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

const (
	// takeoverInputMaxBytes bounds one encoded message before it is decoded.
	takeoverInputMaxBytes = 4096
	takeoverInputMaxText  = 256 // both decoded UTF-8 bytes and UTF-16 units
	takeoverInputMaxWheel = 1200
	// The view size is shim_fetch_browser.c#FETCH_VIEW_W and #FETCH_VIEW_H.
	takeoverInputViewWidth  = 1280
	takeoverInputViewHeight = 800
	takeoverInputWait       = 250 * time.Millisecond
	takeoverInputSpacing    = 8 * time.Millisecond
)

var (
	errTakeoverInputEnded     = errors.New("Input refused: this takeover is no longer active.")
	errTakeoverInputMalformed = errors.New("Input refused: the event is not valid.")
	errTakeoverInputBusy      = errors.New("Input refused: the page is still handling the previous event.")
	errTakeoverInputRate      = errors.New("Input refused: events are arriving too fast.")
	errTakeoverInputExpired   = errors.New("Input not confirmed: the page did not answer in time.")
	errTakeoverInputFailed    = errors.New("Input failed: the page could not take the event.")
)

// takeoverNative is the windowless input of one page; *headlessSurface implements it.
type takeoverNative interface {
	MouseMove(ctx context.Context, x, y float64) error
	MouseClick(ctx context.Context, x, y float64) error
	MouseWheel(ctx context.Context, x, y, dx, dy float64) error
	Key(ctx context.Context, ev browsertools.KeyEvent) error
	Keys(ctx context.Context, events []cef.KeyInput) error
}

// takeoverInputPage is a server-owned page bound for input.
type takeoverInputPage struct {
	native takeoverNative
	// guarded attaches the final admission check that native runs before each unit.
	guarded func(context.Context, func() error) context.Context
	lost    func() bool
}

// Keys sends one stroke as one native unit.
func (s *headlessSurface) Keys(ctx context.Context, events []cef.KeyInput) error {
	if err := s.alive(); err != nil {
		return err
	}
	return s.session.Keys(ctx, events)
}

// takeoverPageInput binds input to the session of a server-owned page.
func takeoverPageInput(page headlessPage) (takeoverInputPage, error) {
	surface, ok := page.host.(*headlessSurface)
	if !ok || surface.session == nil {
		return takeoverInputPage{}, errors.New("takeover input: the page is not a headless agent surface")
	}
	return takeoverInputPage{native: surface, guarded: cef.WithAdditionalInputGuard, lost: func() bool {
		select {
		case <-surface.retired:
			return true
		default:
			return surface.alive() != nil
		}
	}}, nil
}

// takeoverInput is one listener's input: one event in flight and no queue.
type takeoverInput struct {
	l     *takeoverListener
	pages func(takeoverTarget) (takeoverInputPage, error)
	// slot holds one token while an event's native work has not settled.
	slot chan struct{}
	wait time.Duration // takeoverInputWait; a test holding a unit lengthens it

	mu     sync.Mutex
	viewer *takeoverViewer // the claim page and last belong to
	page   takeoverInputPage
	last   time.Time
}

func newTakeoverInput(l *takeoverListener, pages func(takeoverTarget) (takeoverInputPage, error)) *takeoverInput {
	return &takeoverInput{l: l, pages: pages, slot: make(chan struct{}, 1), wait: takeoverInputWait}
}

// handle admits or refuses message for claim v before it returns, and runs the native work beside the caller under work.
// answer waits at most takeoverInputWait; the slot stays taken until the native work settles.
func (in *takeoverInput) handle(ctx context.Context, v *takeoverViewer, message []byte, work *sync.WaitGroup) (answer func() error) {
	refused := func(err error) func() error { return func() error { return err } }
	units, err := parseTakeoverInput(message)
	if err != nil {
		return refused(err)
	}
	page, err := in.bind(v)
	if err != nil {
		return refused(err)
	}
	select {
	case in.slot <- struct{}{}:
	default:
		return refused(errTakeoverInputBusy)
	}
	if !in.paced(v) {
		<-in.slot
		return refused(errTakeoverInputRate)
	}
	wait, cancel := context.WithTimeout(ctx, in.wait)
	done := make(chan error, 1)
	work.Add(1)
	go func() {
		defer work.Done()
		err := in.dispatch(wait, v, page, units)
		<-in.slot
		done <- err
	}()
	return func() error {
		defer cancel()
		select {
		case err := <-done:
			return err
		case <-wait.Done():
			return errTakeoverInputExpired
		}
	}
}

// bind resolves v's page once, from its park's target and nothing in a message.
func (in *takeoverInput) bind(v *takeoverViewer) (takeoverInputPage, error) {
	if !in.current(v) {
		return takeoverInputPage{}, errTakeoverInputEnded
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.viewer != v {
		page, err := in.pages(v.park.target)
		if err != nil {
			return takeoverInputPage{}, errTakeoverInputEnded
		}
		in.viewer, in.page, in.last = v, page, time.Time{}
	}
	if in.page.lost() {
		return takeoverInputPage{}, errTakeoverInputEnded
	}
	return in.page, nil
}

func (in *takeoverInput) paced(v *takeoverViewer) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	now := in.l.now()
	if in.viewer != v || !in.last.IsZero() && now.Sub(in.last) < takeoverInputSpacing {
		return false
	}
	in.last = now
	return true
}

// current reports whether v is the live claim of an unexpired current park.
func (in *takeoverInput) current(v *takeoverViewer) bool {
	in.l.mu.Lock()
	defer in.l.mu.Unlock()
	return v != nil && in.l.viewer == v && in.l.parkCurrentLocked(v.park) && in.l.now().Before(v.park.expires)
}

// grant takes and resolves one native unit, so a park end orders before or after it.
func (in *takeoverInput) grant(v *takeoverViewer) bool {
	unit, err := in.l.grantNativeUnit(v, v.park.target)
	return err == nil && in.l.deliverNativeUnit(unit, func() {}) == nil
}

func (in *takeoverInput) dispatch(wait context.Context, v *takeoverViewer, page takeoverInputPage, units []takeoverInputUnit) error {
	var ended atomic.Bool // the guard runs on the native thread
	// The native wait outlives the caller; the guard still refuses an expired event.
	ctx := page.guarded(context.WithoutCancel(wait), func() error {
		if wait.Err() != nil {
			return errTakeoverInputExpired
		}
		if page.lost() || !in.current(v) || !in.grant(v) {
			ended.Store(true)
			return errTakeoverInputEnded
		}
		return nil
	})
	for _, unit := range units {
		if wait.Err() != nil {
			return errTakeoverInputExpired
		}
		if unit(ctx, page.native) != nil {
			switch {
			case ended.Load() || page.lost() || !in.current(v):
				return errTakeoverInputEnded
			case wait.Err() != nil:
				return errTakeoverInputExpired
			}
			return errTakeoverInputFailed
		}
	}
	return nil
}
