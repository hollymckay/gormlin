//go:build cefnativefixture && linux

package cef

// windowless_native_pages_test.go covers sibling page creation.

// Sibling pages through the production shim and Go routing, against the fake
// CEF of windowless_native_fixture.c. The test goroutine is never the UI
// thread: every shim call runs on the harness pump, which can hold one
// creation request while other requests run, forcing each UI order.

import (
	"context"
	"fmt"
	"testing"
)

// A sibling admitted before its parent closes shares exactly
// the parent's private context, survives the parent, and the context is
// released once after the last page.
func TestWindowlessNativePagesSiblingSharesContextAndRetiresExactly(t *testing.T) {
	x := newNativePages(t)
	base := x.tally()
	first := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/first")
	fo, fSerial := x.open(first)
	shared := x.contextOf(fSerial)
	sib := x.h.OpenAgentSiblingTicket(context.Background(), fo.Session, "https://requested.invalid/sibling")
	_, sSerial := x.open(sib)
	if c := x.tally(); c.Contexts-base.Contexts != 1 || c.Creates-base.Creates != 2 {
		t.Fatalf("two pages made %d contexts in %d creations, want 1 in 2", c.Contexts-base.Contexts, c.Creates-base.Creates)
	}
	if got := x.contextOf(sSerial); got != shared {
		t.Fatalf("sibling runs in context %d, want its parent's %d", got, shared)
	}
	if l := x.ledger(shared); l.Refs != 2 || !l.InMemory || l.OverReleased != 0 {
		t.Fatalf("shared context ledger %+v, want one in-memory reference per page", l)
	}
	x.closePage(first.WindowlessCreationTicket, fSerial, false)
	if l := x.ledger(shared); l.Refs != 1 || l.Destroyed {
		t.Fatalf("after the parent closed the shared context ledger is %+v, want the sibling's one reference", l)
	}
	if o, _ := sib.Observe(); !o.Ready || o.Terminal {
		t.Fatalf("sibling after its parent closed: %+v, want ready", o.WindowlessCreationObservation)
	}
	x.closePage(sib.WindowlessCreationTicket, sSerial, false)
	x.settled(shared)
	for _, serial := range []int{fSerial, sSerial} {
		var refs int
		x.do(func() { refs = nativeFixtureBrowserRefs(serial) })
		if refs != 0 {
			t.Fatalf("browser %d keeps %d references after retirement", serial, refs)
		}
	}
}

// Each page reports its own observed address and title,
// including early updates, a full stream and clears, on its own stream only;
// a stale callback after its slot's browser id is reused changes nothing.
func TestWindowlessNativePagesMetadataRoutesByExactPage(t *testing.T) {
	x := newNativePages(t)
	first := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/first")
	fo, fSerial := x.open(first)
	sib := x.h.OpenAgentSiblingTicket(context.Background(), fo.Session, "https://requested.invalid/sibling")
	so, sSerial := x.open(sib)
	x.metadata(fSerial, 1, "https://observed.test/a")
	x.metadata(fSerial, 2, "Observed A")
	x.metadata(sSerial, 1, "https://observed.test/b")
	for i := 0; i < fetchEventBuffer+4; i++ {
		x.metadata(sSerial, 2, fmt.Sprintf("B %d", i))
	}
	x.metadata(sSerial, 2, "")
	if got := fo.Session.PageMetadata(); got.Address != "https://observed.test/a" || got.Title != "Observed A" || !got.AddressObserved || !got.TitleObserved {
		t.Fatalf("first page metadata %+v", got)
	}
	if got := so.Session.PageMetadata(); got.Address != "https://observed.test/b" || got.Title != "" || !got.TitleObserved {
		t.Fatalf("sibling metadata %+v, want its own address and the cleared title", got)
	}
	events := drainEvents(fo.Session.Events())
	if len(events) != 2 || events[0].Kind != EventAddress || events[0].Address != "https://observed.test/a" ||
		events[1].Kind != EventTitle || events[1].Title != "Observed A" || events[0].Key != fo.Key {
		t.Fatalf("first page stream %+v, want its address then its title", events)
	}
	events = drainEvents(so.Session.Events())
	if len(events) != fetchEventBuffer || events[0].Address != "https://observed.test/b" || events[0].Key != so.Key {
		t.Fatalf("sibling stream holds %d events starting %+v, want a full stream starting with its address", len(events), events)
	}
	if n := len(x.h.events); n != 0 {
		t.Fatalf("%d windowless metadata events reached the host fan-out", n)
	}
	x.closePage(first.WindowlessCreationTicket, fSerial, true)
	x.do(func() { nativeFixtureReuseID(fSerial) })
	// Observations made inside synchronous creation precede the session's
	// registration and must still reach the page, with the stale one dropped.
	nativeFixtureDuringCreate(func(serial int) {
		nativeFixtureMetadata(serial, 1, "https://observed.test/early-c")
		nativeFixtureMetadata(fSerial, 2, "Stale early")
		nativeFixtureMetadata(serial, 2, "Early C")
	})
	third := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/third")
	to, tSerial := x.open(third)
	nativeFixtureDuringCreate(nil)
	if got := to.Session.PageMetadata(); got.Address != "https://observed.test/early-c" || got.Title != "Early C" || !got.AddressObserved || !got.TitleObserved {
		t.Fatalf("page observed during creation reports %+v, want its early address and title", got)
	}
	events = drainEvents(to.Session.Events())
	if len(events) != 2 || events[0].Kind != EventAddress || events[0].Address != "https://observed.test/early-c" ||
		events[1].Kind != EventTitle || events[1].Title != "Early C" || events[0].Key != to.Key || events[1].Key != to.Key {
		t.Fatalf("page observed during creation streamed %+v, want its early address then title", events)
	}
	x.metadata(tSerial, 1, "https://observed.test/c")
	x.metadata(fSerial, 1, "https://stale.test/")
	x.metadata(fSerial, 2, "Stale")
	if got := to.Session.PageMetadata(); got.Address != "https://observed.test/c" || got.Title != "Early C" {
		t.Fatalf("page in the reused slot reports %+v, want only its own address and title", got)
	}
	if got := fo.Session.PageMetadata(); got.Address != "https://observed.test/a" || got.Title != "Observed A" {
		t.Fatalf("retired page metadata changed to %+v", got)
	}
	x.do(func() { nativeFixtureDestroy(fSerial) })
	x.closePage(sib.WindowlessCreationTicket, sSerial, false)
	x.closePage(third.WindowlessCreationTicket, tSerial, false)
	x.settled(x.contextOf(fSerial))
	x.settled(x.contextOf(tSerial))
}
