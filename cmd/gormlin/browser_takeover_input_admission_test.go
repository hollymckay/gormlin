//go:build unix

package main

// browser_takeover_input_admission_test.go covers operator input limits.

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// Class 6: only the live claim of a live park reaches the page, decided at the native grant.
func TestBrowserTakeoverInputAdmission(t *testing.T) {
	click := []byte(`{"kind":"click","x":1,"y":2}`)
	l, clock := startTestTakeover(t)
	f := &takeoverInputFake{}
	in := newTakeoverInput(l, f.pages)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), nil, click), errTakeoverInputEnded)
	p, v := claimTakeoverInput(t, l)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), &takeoverViewer{park: p}, click), errTakeoverInputEnded)
	_, err := l.admit(takeoverValid(l, mintTestTicket(t, l, p), takeoverTestCredential))
	takeoverRefusedWith(t, err, takeoverSlotTaken)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, click), nil, "click 1 2")
	if !slices.Equal(f.targets, []takeoverTarget{takeoverTestTarget}) {
		t.Fatalf("pages resolved for %v, want the park's target once", f.targets)
	}
	l.endPark(p)

	ends := map[string]func(*takeoverPark, *takeoverViewer){
		"park end": func(p *takeoverPark, _ *takeoverViewer) { l.endPark(p) },
		"claim":    func(_ *takeoverPark, v *takeoverViewer) { l.endViewer(v) },
		"tab loss": func(*takeoverPark, *takeoverViewer) { f.gone.Store(true) },
		"expiry":   func(*takeoverPark, *takeoverViewer) { clock.advance(browserMCPTakeoverDeadline) },
	}
	for name, end := range ends {
		for _, beforeGrant := range []bool{true, false} {
			t.Run(fmt.Sprint(name, " before grant ", beforeGrant), func(t *testing.T) {
				f.gone.Store(false)
				f.before, f.after = nil, nil
				p, v := claimTakeoverInput(t, l)
				defer l.endViewer(v)
				defer l.endPark(p)
				clock.advance(takeoverInputSpacing)
				var once sync.Once
				revoke := func() { once.Do(func() { end(p, v) }) }
				var granted []string
				if beforeGrant {
					f.before = revoke // accepted, not yet granted: no effect
				} else {
					f.after, granted = revoke, []string{"char a"} // only the granted unit finishes
				}
				wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, []byte(`{"kind":"text","text":"ab"}`)), errTakeoverInputEnded, granted...)
				clock.advance(takeoverInputSpacing)
				wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, click), errTakeoverInputEnded)
			})
		}
	}
	f.gone.Store(false)
	f.before, f.after = nil, nil
	_, fresh := claimTakeoverInput(t, l)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), fresh, click), nil, "click 1 2")
}

// Classes 2 and 4: a blocked page takes one event, queues none and frees the slot only when it settles.
func TestBrowserTakeoverInputBound(t *testing.T) {
	click := []byte(`{"kind":"click","x":1,"y":2}`)
	l, clock := startTestTakeover(t)
	held, release := make(chan struct{}), make(chan struct{})
	f := &takeoverInputFake{}
	in := newTakeoverInput(l, f.pages)
	_, v := claimTakeoverInput(t, l)
	var once sync.Once
	f.after = func() {
		once.Do(func() {
			close(held)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		})
	}
	ctx, cancel := context.WithCancel(takeoverCtx(t))
	first := make(chan error, 1)
	go func() { first <- handleTakeoverInput(in, ctx, v, []byte(`{"kind":"text","text":"abc"}`)) }()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("no unit was granted within 5 s")
	}
	flood := func() {
		t.Helper()
		for range 32 {
			clock.advance(takeoverInputSpacing)
			if err := handleTakeoverInput(in, takeoverCtx(t), v, click); err != errTakeoverInputBusy {
				t.Fatalf("answer %v while a unit is unsettled, want busy", err)
			}
		}
	}
	flood()
	cancel()
	select {
	case err := <-first:
		if err != errTakeoverInputExpired {
			t.Fatalf("answer %v for the ended wait, want expired", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller's wait did not end within 5 s")
	}
	flood()
	close(release)
	takeoverInputSettled(t, in)
	wantTakeoverInput(t, f, nil, nil, "char a") // no further text unit and no replay

	clock.advance(takeoverInputSpacing)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, click), nil, "click 1 2")
	clock.advance(takeoverInputSpacing - time.Millisecond)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, click), errTakeoverInputRate)
	clock.advance(time.Millisecond)
	wantTakeoverInput(t, f, handleTakeoverInput(in, takeoverCtx(t), v, click), nil, "click 1 2")
}
