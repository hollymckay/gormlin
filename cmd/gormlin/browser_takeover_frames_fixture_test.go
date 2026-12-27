//go:build unix

package main

// browser_takeover_frames_fixture_test.go covers frame server fixtures.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// takeoverUI stands in for the CEF UI thread: one pump runs dispatched effects
// in order until stop, after which the test takes each queued effect itself.
type takeoverUI struct {
	jobs    chan func()
	halt    chan struct{}
	stopped chan struct{}
}

func newTakeoverUI(t *testing.T) *takeoverUI {
	u := &takeoverUI{jobs: make(chan func()), halt: make(chan struct{}), stopped: make(chan struct{})}
	go func() {
		defer close(u.stopped)
		for {
			select {
			case job := <-u.jobs:
				job()
			case <-u.halt:
				return
			}
		}
	}()
	t.Cleanup(func() { u.stop(t) })
	return u
}

func (u *takeoverUI) dispatch(ctx context.Context, effect func() error) error {
	done := make(chan error, 1)
	select {
	case u.jobs <- func() { done <- effect() }:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *takeoverUI) stop(t *testing.T) {
	select {
	case <-u.halt:
	default:
		close(u.halt)
	}
	select {
	case <-u.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("UI pump did not stop within 5 s")
	}
}

// next takes the next queued effect once the pump has stopped.
func (u *takeoverUI) next(t *testing.T) func() {
	t.Helper()
	select {
	case job := <-u.jobs:
		return job
	case <-time.After(5 * time.Second):
		t.Fatal("no effect was dispatched within 5 s")
		return nil
	}
}

func takeoverCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func newTakeoverBench(t *testing.T, u *takeoverUI) *cef.AgentFrameBench {
	t.Helper()
	b, err := cef.NewAgentFrameBench(takeoverCtx(t), u.dispatch)
	if err != nil {
		t.Fatalf("bench: %v", err)
	}
	// The native slot table is process-wide, so every bench slot is retired; a retired bench dispatches nothing.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = b.Retire(ctx)
	})
	return b
}

func solidBGRA(w, h int, r, g, b byte) []byte {
	return bytes.Repeat([]byte{b, g, r, 255}, w*h)
}

func paintTakeover(t *testing.T, b *cef.AgentFrameBench, w, h int, r, g, bl byte) {
	t.Helper()
	if res, err := b.Paint(takeoverCtx(t), solidBGRA(w, h, r, g, bl), w, h); err != nil || res != cef.AgentFrameStored {
		t.Fatalf("paint %dx%d: result %d err %v, want stored", w, h, res, err)
	}
}

type takeoverFramesFixture struct {
	l      *takeoverListener
	f      *takeoverFrames
	ticks  chan time.Time
	writes chan chan struct{}
	// poised makes the parked write ignore cancellation, as a write past its check does.
	poised atomic.Bool
	// holdUpgrade parks each upgrade after it switched protocols until the listener closes.
	holdUpgrade atomic.Bool
	upgraded    chan struct{}
	cleanup     chan struct{} // closed first at cleanup, so no poised write outlives the test
}

// startTakeoverFrames starts the listener with the frame routes, manual ticks
// and, when gate is set, every frame write parked until the test releases it.
func startTakeoverFrames(t *testing.T, pages map[takeoverTarget]takeoverFrameSource, gate bool) *takeoverFramesFixture {
	t.Helper()
	fx := &takeoverFramesFixture{ticks: make(chan time.Time), writes: make(chan chan struct{}),
		upgraded: make(chan struct{}), cleanup: make(chan struct{})}
	cfg := takeoverFramesConfig{
		pages: func(target takeoverTarget) (takeoverFrameSource, error) {
			if s, ok := pages[target]; ok {
				return s, nil
			}
			return nil, errors.New("no page")
		},
		ticks: func() (<-chan time.Time, func()) { return fx.ticks, func() {} },
		afterUpgrade: func(closing <-chan struct{}) {
			if !fx.holdUpgrade.Load() {
				return
			}
			select {
			case fx.upgraded <- struct{}{}:
			case <-closing:
			}
			<-closing
		},
	}
	if gate {
		cfg.beforeWrite = func(ctx context.Context) {
			release := make(chan struct{})
			select {
			case fx.writes <- release:
			case <-ctx.Done():
				return
			}
			cancelled := ctx.Done()
			if fx.poised.Load() {
				cancelled = nil
			}
			select {
			case <-release:
			case <-cancelled:
			case <-fx.cleanup:
			}
		}
	}
	path := writeTakeoverCredential(t, t.TempDir(), takeoverTestCredential+"\n", 0o600)
	l, err := startTakeoverListener(takeoverConfig{addr: "127.0.0.1:0", credentialPath: path, routes: takeoverFramesRoutes(cfg)})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(l.close)
	t.Cleanup(func() { close(fx.cleanup) })
	fx.l, fx.f = l, l.routes.(*takeoverFrames)
	return fx
}

// parkedUpgrade waits until an upgrade has switched protocols and is held before its stream starts.
func (fx *takeoverFramesFixture) parkedUpgrade(t *testing.T) {
	t.Helper()
	select {
	case <-fx.upgraded:
	case <-time.After(5 * time.Second):
		t.Fatal("no upgrade reached the hold within 5 s")
	}
}

// earlyDataUpgrade sends d's handshake and bytes after it in one write, so
// Upgrade fails after admission; it returns what the server answered within 5 s.
func (fx *takeoverFramesFixture) earlyDataUpgrade(t *testing.T, d takeoverDial) string {
	t.Helper()
	nc, err := net.DialTimeout("tcp", fx.l.addr(), 5*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer nc.Close()
	q := url.Values{"session": {d.target.session}, "tab": {d.target.tab}, "ticket": {d.ticket}}
	req := "GET " + takeoverFramesPath + "?" + q.Encode() + " HTTP/1.1\r\nHost: " + d.host + "\r\nOrigin: " + d.origin +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" +
		"\r\nSec-WebSocket-Protocol: " + strings.Join(d.protocols, ", ") + "\r\n\r\nearly"
	_ = nc.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := nc.Write([]byte(req)); err != nil {
		t.Fatalf("handshake write: %v", err)
	}
	answer, _ := io.ReadAll(io.LimitReader(nc, 4096))
	return string(answer)
}

func (fx *takeoverFramesFixture) tick(t *testing.T) {
	t.Helper()
	select {
	case fx.ticks <- time.Time{}:
	case <-time.After(5 * time.Second):
		t.Fatal("no producer took a tick within 5 s")
	}
}

// parkedWrite returns the release of the next write, which waits at the gate.
func (fx *takeoverFramesFixture) parkedWrite(t *testing.T) chan struct{} {
	t.Helper()
	select {
	case release := <-fx.writes:
		return release
	case <-time.After(5 * time.Second):
		t.Fatal("no frame write reached the gate within 5 s")
		return nil
	}
}

func (fx *takeoverFramesFixture) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		n, changed := fx.f.active()
		if n == 0 && !fx.l.stats().viewer {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("%d streams still active after 5 s (viewer claimed %t)", n, fx.l.stats().viewer)
		}
	}
}
