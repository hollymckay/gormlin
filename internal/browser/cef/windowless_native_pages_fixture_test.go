//go:build cefnativefixture && linux

package cef

// windowless_native_pages_fixture_test.go covers native page fixtures.

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

const nativePagesBound = 5 * time.Second

type holdDispatch struct{}

type nativePages struct {
	t      *testing.T
	h      *Host
	calls  chan func()
	held   chan *doRequest
	closes chan int
	stop   chan struct{}
	done   chan struct{}
}

func newNativePages(t *testing.T) *nativePages {
	t.Helper()
	h := &Host{log: slog.New(slog.NewTextHandler(io.Discard, nil)), cmdCh: make(chan *doRequest, 64),
		browserStopCh: make(chan *doRequest, 4), events: make(chan Event, 256), stopCh: make(chan struct{}), doneCh: make(chan struct{}),
		handles: map[Handle]struct{}{}, closeWaiters: map[Handle][]chan struct{}{}, closedAcks: map[Handle]struct{}{},
		rendererGone: map[Handle]RenderGoneInfo{}}
	h.initLifecycle()
	x := &nativePages{t: t, h: h, calls: make(chan func()), held: make(chan *doRequest, 4), closes: make(chan int, 16),
		stop: make(chan struct{}), done: make(chan struct{})}
	nativeFixtureInstall(x.closes)
	setActiveHost(h)
	go x.pump()
	x.do(func() {
		if !nativeFixtureStart(h.life.epoch) {
			t.Error("fixture host contexts did not start")
		}
	})
	t.Cleanup(func() {
		x.do(nativeFixtureStop)
		close(x.stop)
		<-x.done
		close(h.doneCh)
		clearActiveHost(h)
	})
	return x
}

// pump is the UI thread: it runs every request except one whose context
// carries holdDispatch, which waits in held until the test releases it.
func (x *nativePages) pump() {
	defer close(x.done)
	for {
		select {
		case r := <-x.h.cmdCh:
			if r.ctx.Value(holdDispatch{}) != nil {
				x.held <- r
				continue
			}
			x.h.executeRequest(r)
		case r := <-x.h.browserStopCh:
			x.h.executeRequest(r)
		case f := <-x.calls:
			f()
		case <-x.stop:
			return
		}
	}
}

func (x *nativePages) do(f func()) {
	x.t.Helper()
	ran := make(chan struct{})
	timer := time.NewTimer(nativePagesBound)
	defer timer.Stop()
	select {
	case x.calls <- func() { f(); close(ran) }:
	case <-timer.C:
		x.t.Fatal("UI pump did not accept a call")
	}
	select {
	case <-ran:
	case <-timer.C:
		x.t.Fatal("UI call did not return")
	}
}

func (x *nativePages) takeHeld() *doRequest {
	x.t.Helper()
	select {
	case r := <-x.held:
		return r
	case <-time.After(nativePagesBound):
		x.t.Fatal("held creation request never reached the UI thread")
		return nil
	}
}

func (x *nativePages) tally() (c nativeFixtureCounts) {
	x.do(func() { c = nativeFixtureTally() })
	return c
}

func (x *nativePages) ledger(id int) (l nativeFixtureContext) {
	x.do(func() { l = nativeFixtureContextLedger(id) })
	return l
}

func (x *nativePages) contextOf(serial int) (id int) {
	x.do(func() { id = nativeFixtureBrowserContext(serial) })
	return id
}

func (x *nativePages) metadata(serial, field int, value string) {
	x.t.Helper()
	var ok bool
	x.do(func() { ok = nativeFixtureMetadata(serial, field, value) })
	if !ok {
		x.t.Fatalf("browser %d has no display handler for its address and title", serial)
	}
}

// open waits for a published page and returns it with its fake browser serial.
func (x *nativePages) open(t *AgentCreationTicket) (AgentCreationObservation, int) {
	x.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativePagesBound)
	defer cancel()
	o, err := t.Wait(ctx)
	if err != nil {
		x.t.Fatalf("page did not open: %v", err)
	}
	return o, x.tally().Browsers
}

func (x *nativePages) refused(t *AgentCreationTicket) error {
	x.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativePagesBound)
	defer cancel()
	_, err := t.Wait(ctx)
	if err == nil {
		x.t.Fatal("creation was published, want a refusal")
	}
	x.retired(t.WindowlessCreationTicket)
	return err
}

func (x *nativePages) retired(t *WindowlessCreationTicket) {
	x.t.Helper()
	select {
	case <-t.Retired():
	case <-time.After(nativePagesBound):
		x.t.Fatal("creation owner did not retire")
	}
}

// closePage abandons t, waits for its native close request, then delivers
// OnBeforeClose; linger keeps the native object alive for a late callback.
func (x *nativePages) closePage(t *WindowlessCreationTicket, serial int, linger bool) {
	x.t.Helper()
	t.Abandon()
	select {
	case got := <-x.closes:
		if got != serial {
			x.t.Fatalf("native close requested for browser %d, want %d", got, serial)
		}
	case <-time.After(nativePagesBound):
		x.t.Fatalf("no native close requested for browser %d", serial)
	}
	x.do(func() { nativeFixtureFinishClose(serial, linger) })
	x.retired(t)
}

func (x *nativePages) settled(id int) {
	x.t.Helper()
	l := x.ledger(id)
	if !l.Destroyed || l.Refs != 0 || l.Releases != l.AddRefs+1 || l.OverReleased != 0 {
		x.t.Fatalf("context %d ledger %+v, want destroyed with every reference released once", id, l)
	}
	if c := x.tally(); c.OverReleased != 0 {
		x.t.Fatalf("fake CEF saw %d releases past zero", c.OverReleased)
	}
}

func sameNativeWork(a, b nativeFixtureCounts) bool {
	return a.Creates == b.Creates && a.Contexts == b.Contexts && a.Acquisitions == b.Acquisitions
}

func drainEvents(ch <-chan Event) []Event {
	var out []Event
	for {
		select {
		case ev := <-ch:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func holding() context.Context { return context.WithValue(context.Background(), holdDispatch{}, true) }
