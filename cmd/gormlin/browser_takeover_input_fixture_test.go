//go:build unix

package main

// browser_takeover_input_fixture_test.go covers operator input fixtures.

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

type takeoverGuardKey struct{}

// takeoverInputFake runs the attached guard before recording a unit, as the
// native thread does.
type takeoverInputFake struct {
	mu            sync.Mutex
	calls         []string
	targets       []takeoverTarget
	before, after func() // around the guard
	fail          error
	gone          atomic.Bool
	ran           chan struct{}
}

func (f *takeoverInputFake) pages(target takeoverTarget) (takeoverInputPage, error) {
	f.mu.Lock()
	f.targets = append(f.targets, target)
	f.mu.Unlock()
	return takeoverInputPage{native: f, lost: f.gone.Load, guarded: func(ctx context.Context, guard func() error) context.Context {
		return context.WithValue(ctx, takeoverGuardKey{}, guard)
	}}, nil
}

func (f *takeoverInputFake) unit(ctx context.Context, call string) error {
	if f.before != nil {
		f.before()
	}
	if err := ctx.Value(takeoverGuardKey{}).(func() error)(); err != nil {
		return err
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	if f.after != nil {
		f.after()
	}
	if f.ran != nil {
		f.ran <- struct{}{}
	}
	return f.fail
}

func (f *takeoverInputFake) taken() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func (f *takeoverInputFake) MouseMove(ctx context.Context, x, y float64) error {
	return f.unit(ctx, fmt.Sprint("move ", x, y))
}

func (f *takeoverInputFake) MouseClick(ctx context.Context, x, y float64) error {
	return f.unit(ctx, fmt.Sprint("click ", x, y))
}

func (f *takeoverInputFake) MouseWheel(ctx context.Context, x, y, dx, dy float64) error {
	return f.unit(ctx, fmt.Sprint("wheel ", x, y, dx, dy))
}

func (f *takeoverInputFake) Key(ctx context.Context, ev browsertools.KeyEvent) error {
	if ev.IsEnter {
		return f.unit(ctx, "enter")
	}
	return f.unit(ctx, "char "+string(ev.Character))
}

func (f *takeoverInputFake) Keys(ctx context.Context, events []cef.KeyInput) error {
	call := "keys"
	for _, e := range events {
		call += fmt.Sprintf(" %d:%d", e.EventType, e.WindowsKeyCode)
	}
	return f.unit(ctx, call)
}

// takeoverHeldWrites accepts connections whose first write after arming waits for release.
type takeoverHeldWrites struct {
	net.Listener
	armed            atomic.Bool
	writing, release chan struct{}
}

func (h *takeoverHeldWrites) Accept() (net.Conn, error) {
	c, err := h.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return takeoverHeldConn{c, h}, nil
}

type takeoverHeldConn struct {
	net.Conn
	h *takeoverHeldWrites
}

func (c takeoverHeldConn) Write(p []byte) (int, error) {
	if c.h.armed.CompareAndSwap(true, false) {
		close(c.h.writing)
		select {
		case <-c.h.release:
		case <-time.After(5 * time.Second):
		}
	}
	return c.Conn.Write(p)
}

func claimTakeoverInput(t *testing.T, l *takeoverListener) (*takeoverPark, *takeoverViewer) {
	t.Helper()
	p := beginTestPark(t, l)
	v, err := l.admit(takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	return p, v
}

func wantTakeoverInput(t *testing.T, f *takeoverInputFake, err, want error, calls ...string) {
	t.Helper()
	if got := f.taken(); err != want || !slices.Equal(got, calls) {
		t.Fatalf("answer %v with native %q, want %v with %q", err, got, want, calls)
	}
}

// handleTakeoverInput delivers one message and waits for its answer.
func handleTakeoverInput(in *takeoverInput, ctx context.Context, v *takeoverViewer, message []byte) error {
	return in.handle(ctx, v, message, &sync.WaitGroup{})()
}

// takeoverInputSettled waits until no native work holds the slot.
func takeoverInputSettled(t *testing.T, in *takeoverInput) {
	t.Helper()
	select {
	case in.slot <- struct{}{}:
		<-in.slot
	case <-time.After(5 * time.Second):
		t.Fatal("the input slot was not released within 5 s")
	}
}
