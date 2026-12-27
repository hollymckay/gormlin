//go:build unix

package main

// browser_takeover_frames_newest_test.go covers newest frame delivery.

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// The viewer sees only real paints of the admitted page: no frame
// before a paint or on an unchanged sequence, only the in-flight and newest
// frames across a stalled write, none after retirement, and native store and
// copy refuse over-cap sizes and bad destinations before they allocate or write.
func TestBrowserTakeoverFramesNewest(t *testing.T) {
	ui := newTakeoverUI(t)
	ctx := takeoverCtx(t)

	native := newTakeoverBench(t, ui)
	if _, ok, err := native.NewerFrame(ctx, 0); ok || err != nil {
		t.Fatalf("before paint: frame %t err %v, want none", ok, err)
	}
	paintTakeover(t, native, 2, 2, 10, 20, 30)
	want := solidBGRA(2, 2, 10, 20, 30)
	kept := func(step string) {
		t.Helper()
		f, ok, err := native.NewerFrame(ctx, 0)
		if err != nil || !ok || f.Width != 2 || f.Height != 2 || f.Seq != 1 || !bytes.Equal(f.BGRA, want) {
			t.Fatalf("%s: frame %dx%d seq %d ok %t err %v, want the 2x2 paint at seq 1", step, f.Width, f.Height, f.Seq, ok, err)
		}
	}
	kept("first paint")
	if res, _ := native.Paint(ctx, make([]byte, 4*4096*2049), 4096, 2049); res != cef.AgentFrameOverCap {
		t.Fatalf("over-cap paint: result %d, want over cap", res)
	}
	kept("after an over-cap paint")
	for _, d := range [][2]int{{46341, 46341}, {1 << 30, 2}, {2, 1 << 30}} {
		if res, _ := native.Paint(ctx, make([]byte, 4), d[0], d[1]); res != cef.AgentFrameOverCap {
			t.Fatalf("overflowing paint %dx%d: result %d, want over cap", d[0], d[1], res)
		}
	}
	for _, d := range [][2]int{{0, 2}, {2, -1}} {
		if res, _ := native.Paint(ctx, make([]byte, 16), d[0], d[1]); res != cef.AgentFrameInvalid {
			t.Fatalf("paint %dx%d: result %d, want invalid", d[0], d[1], res)
		}
	}
	if res, _ := native.Paint(ctx, nil, 2, 2); res != cef.AgentFrameInvalid {
		t.Fatalf("null paint: result %d, want invalid", res)
	}
	var wide int64 = 1<<32 + 2 // truncates to 2 as a C int
	for _, c := range []struct {
		name string
		src  []byte
		w, h int
	}{{"one byte for 1x1", solidBGRA(1, 1, 1, 2, 3)[:1], 1, 1}, {"width past C int", make([]byte, 16), int(wide), 2}} {
		if res, _ := native.Paint(ctx, c.src, c.w, c.h); res != cef.AgentFrameInvalid {
			t.Fatalf("paint %s: result %d, want invalid before native reads past the slice", c.name, res)
		}
	}
	kept("after refused paints")
	sentinel := bytes.Repeat([]byte{0xEE}, 16)
	for _, c := range []struct {
		name     string
		dst      []byte
		capacity int
	}{{"null", nil, 16}, {"negative", bytes.Clone(sentinel)[:16:16], -1}, {"short", bytes.Clone(sentinel)[:15:15], 15},
		{"capacity above its length", bytes.Clone(sentinel)[:1:16], 16}} {
		res, err := native.Copy(ctx, c.dst, c.capacity)
		if err != nil || res != 0 || (c.dst != nil && !bytes.Equal(c.dst[:cap(c.dst)], sentinel[:cap(c.dst)])) {
			t.Fatalf("%s destination: result %d err %v, want refused and unwritten", c.name, res, err)
		}
	}
	if dst := bytes.Clone(sentinel); func() int { res, _ := native.Copy(ctx, dst, 16); return res }() != 1 || !bytes.Equal(dst, want) {
		t.Fatal("exact destination was not copied")
	}
	if err := native.Retire(ctx); err != nil {
		t.Fatalf("retire the native bench: %v", err)
	}

	page := newTakeoverBench(t, ui)
	fx := startTakeoverFrames(t, map[takeoverTarget]takeoverFrameSource{takeoverTestTarget: page}, true)
	p := beginTestPark(t, fx.l)
	conn := fx.admitViewer(t, fx.browserDial(mintTestTicket(t, fx.l, p)))
	fx.tick(t)
	fx.tick(t)
	paintTakeover(t, page, 64, 48, 220, 20, 20)
	fx.tick(t)
	inFlight := fx.parkedWrite(t)
	paintTakeover(t, page, 64, 48, 20, 220, 20)
	fx.tick(t)
	paintTakeover(t, page, 64, 48, 20, 20, 220)
	fx.tick(t)
	paintTakeover(t, page, 32, 16, 230, 230, 20)
	fx.tick(t)
	fx.tick(t)
	close(inFlight)
	readTakeoverFrame(t, conn, 64, 48, 220, 20, 20)
	close(fx.parkedWrite(t))
	readTakeoverFrame(t, conn, 32, 16, 230, 230, 20)
	fx.tick(t)
	fx.tick(t)
	paintTakeover(t, page, 48, 32, 240, 240, 240)
	fx.tick(t)
	close(fx.parkedWrite(t))
	readTakeoverFrame(t, conn, 48, 32, 240, 240, 240)
	_ = conn.Close()
	fx.waitIdle(t)

	// A write poised past its cancellation keeps the ended park's slot until its stream joins.
	conn = fx.admitViewer(t, fx.browserDial(mintTestTicket(t, fx.l, p)))
	fx.poised.Store(true)
	fx.tick(t)
	poised := fx.parkedWrite(t)
	fx.l.endPark(p)
	takeoverStreamEnded(t, conn)
	p = beginTestPark(t, fx.l)
	fx.refusedUpgrade(t, fx.browserDial(mintTestTicket(t, fx.l, p)), http.StatusForbidden, takeoverSlotTaken)
	fx.poised.Store(false)
	close(poised)
	fx.waitIdle(t)

	conn = fx.admitViewer(t, fx.browserDial(mintTestTicket(t, fx.l, p)))
	fx.tick(t)
	close(fx.parkedWrite(t))
	readTakeoverFrame(t, conn, 48, 32, 240, 240, 240)
	paintTakeover(t, page, 48, 32, 20, 20, 20)
	ui.stop(t)
	fx.tick(t)
	queuedRead := ui.next(t)
	retired, retireCtx := make(chan error, 1), takeoverCtx(t)
	go func() { retired <- page.Retire(retireCtx) }()
	ui.next(t)()
	if err := <-retired; err != nil {
		t.Fatalf("retire: %v", err)
	}
	queuedRead()
	takeoverStreamEnded(t, conn)
	fx.waitIdle(t)
}
