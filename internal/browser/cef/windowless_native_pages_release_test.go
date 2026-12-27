//go:build cefnativefixture && linux

package cef

// windowless_native_pages_release_test.go covers native page teardown and refusal.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Failed and abandoned creations release each context reference
// once, before native admission nothing is acquired, and an abandon after
// native admission retires the page without publishing it.
func TestWindowlessNativePagesFailureAndAbandonReleaseOnce(t *testing.T) {
	x := newNativePages(t)
	x.do(nativeFixtureFailNextCreate)
	failed := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/failed")
	x.refused(failed)
	x.settled(x.tally().Contexts)

	parent := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/parent")
	po, pSerial := x.open(parent)
	shared := x.contextOf(pSerial)
	x.do(nativeFixtureFailNextCreate)
	x.refused(x.h.OpenAgentSiblingTicket(context.Background(), po.Session, "https://requested.invalid/failed-sibling"))
	if l := x.ledger(shared); l.Refs != 1 || l.OverReleased != 0 {
		t.Fatalf("after a failed sibling the shared context ledger is %+v, want the parent's one reference", l)
	}

	early := x.h.OpenAgentSiblingTicket(holding(), po.Session, "https://requested.invalid/early")
	r := x.takeHeld()
	early.Abandon()
	before := x.tally()
	x.do(func() { x.h.executeRequest(r) })
	x.refused(early)
	if after := x.tally(); !sameNativeWork(before, after) {
		t.Fatalf("abandon before admission still did native work: %+v then %+v", before, after)
	}

	late := x.h.OpenAgentSiblingTicket(holding(), po.Session, "https://requested.invalid/late")
	r = x.takeHeld()
	nativeFixtureDuringCreate(func(int) { late.Abandon() })
	x.do(func() { x.h.executeRequest(r) })
	nativeFixtureDuringCreate(nil)
	lSerial := x.tally().Browsers
	if got := x.contextOf(lSerial); got != shared {
		t.Fatalf("abandoned sibling ran in context %d, want %d", got, shared)
	}
	select {
	case got := <-x.closes:
		if got != lSerial {
			t.Fatalf("cleanup closed browser %d, want the abandoned sibling %d", got, lSerial)
		}
		x.do(func() { nativeFixtureFinishClose(got, false) })
	case <-time.After(nativePagesBound):
		t.Fatal("abandoned sibling was not closed")
	}
	x.refused(late)
	if o, _ := late.Observe(); o.Ready || !o.Created || !o.Closed {
		t.Fatalf("abandoned sibling %+v, want created, closed and never ready", o.WindowlessCreationObservation)
	}
	if l := x.ledger(shared); l.Refs != 1 || l.OverReleased != 0 {
		t.Fatalf("after the abandoned sibling the shared context ledger is %+v, want the parent's one reference", l)
	}
	x.closePage(parent.WindowlessCreationTicket, pSerial, false)
	x.settled(shared)
}

// A queued sibling loses to its parent's close, both while
// the parent is still closing and after it retired and its browser id was
// reused, with no context acquired and no browser created.
func TestWindowlessNativePagesQueuedSiblingLosesToClose(t *testing.T) {
	for _, retire := range []bool{false, true} {
		t.Run(fmt.Sprintf("retired=%t", retire), func(t *testing.T) {
			x := newNativePages(t)
			parent := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/parent")
			po, pSerial := x.open(parent)
			shared := x.contextOf(pSerial)
			sib := x.h.OpenAgentSiblingTicket(holding(), po.Session, "https://requested.invalid/sibling")
			r := x.takeHeld()
			var reuse *AgentCreationTicket
			var rSerial int
			if retire {
				x.closePage(parent.WindowlessCreationTicket, pSerial, false)
				x.do(func() { nativeFixtureReuseID(pSerial) })
				reuse = x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/reuse")
				_, rSerial = x.open(reuse)
			} else {
				parent.Abandon()
				select {
				case <-x.closes:
				case <-time.After(nativePagesBound):
					t.Fatal("parent close was not requested")
				}
			}
			before := x.tally()
			x.do(func() { x.h.executeRequest(r) })
			if err := x.refused(sib); !errors.Is(err, ErrSiblingParentUnavailable) {
				t.Fatalf("queued sibling error %v, want ErrSiblingParentUnavailable", err)
			}
			if after := x.tally(); !sameNativeWork(before, after) {
				t.Fatalf("refused sibling did native work: %+v then %+v", before, after)
			}
			if retire {
				x.closePage(reuse.WindowlessCreationTicket, rSerial, false)
				x.settled(x.contextOf(rSerial))
			} else {
				x.do(func() { nativeFixtureFinishClose(pSerial, false) })
				x.retired(parent.WindowlessCreationTicket)
			}
			x.settled(shared)
		})
	}
}

// A web_fetch parent, another host's page and a missing parent are
// refused with no context acquired and no browser created.
func TestWindowlessNativePagesRefusesNonAgentAndForeignParent(t *testing.T) {
	x := newNativePages(t)
	fetch := x.h.createWindowless(context.Background(), "https://requested.invalid/fetch", false)
	ctx, cancel := context.WithTimeout(context.Background(), nativePagesBound)
	defer cancel()
	fetchOpen, err := fetch.Wait(ctx)
	if err != nil {
		t.Fatalf("fetch page did not open: %v", err)
	}
	fSerial := x.tally().Browsers
	agent := x.h.OpenAgentBrowserTicket(context.Background(), "https://requested.invalid/agent")
	ao, aSerial := x.open(agent)

	other := &Host{log: x.h.log, cmdCh: make(chan *doRequest, 4), browserStopCh: make(chan *doRequest, 1), stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	other.initLifecycle()
	otherDone := make(chan struct{})
	go func() {
		defer close(otherDone)
		for {
			select {
			case r := <-other.cmdCh:
				other.executeRequest(r)
			case <-other.stopCh:
				return
			}
		}
	}()
	defer func() { close(other.stopCh); <-otherDone; close(other.doneCh) }()

	before := x.tally()
	for name, refused := range map[string]*AgentCreationTicket{
		"web_fetch parent": x.h.OpenAgentSiblingTicket(context.Background(), &AgentSession{fetchOpen.Session}, "https://requested.invalid/s1"),
		"foreign host":     other.OpenAgentSiblingTicket(context.Background(), ao.Session, "https://requested.invalid/s2"),
		"no parent":        x.h.OpenAgentSiblingTicket(context.Background(), nil, "https://requested.invalid/s3"),
	} {
		if err := x.refused(refused); !errors.Is(err, ErrSiblingParentUnavailable) {
			t.Fatalf("%s: error %v, want ErrSiblingParentUnavailable", name, err)
		}
	}
	if after := x.tally(); !sameNativeWork(before, after) {
		t.Fatalf("refused siblings did native work: %+v then %+v", before, after)
	}
	x.closePage(fetch, fSerial, false)
	x.closePage(agent.WindowlessCreationTicket, aSerial, false)
	x.settled(x.contextOf(fSerial))
	x.settled(x.contextOf(aSerial))
}
