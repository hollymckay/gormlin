package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// observedCreation is a fake sibling creation whose native observation is
// unlike its requested URL, as a page that redirected or set its own title.
type observedCreation struct {
	*fakeHeadlessCreation
	observed cef.PageMetadata
}

func (c observedCreation) PageMetadata() cef.PageMetadata { return c.observed }

type siblingCall struct {
	parent headlessCreation
	url    string
}

type siblingPorts struct {
	mu    sync.Mutex
	calls []siblingCall
}

func (s *siblingPorts) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *siblingPorts) call(i int) siblingCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[i]
}

// newSiblingPool is the fake pool of browser_mcp_session_test.go with a sibling
// port that records each call's parent and requested URL.
func newSiblingPool(t *testing.T, manual bool) (*fakeHeadlessNative, *headlessBrowsers, *siblingPorts) {
	t.Helper()
	native, pool := newFakeHeadlessPool(t)
	native.manual = manual
	ports := &siblingPorts{}
	pool.sibling = func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
		ports.mu.Lock()
		ports.calls = append(ports.calls, siblingCall{parent, url})
		ports.mu.Unlock()
		c := native.open(ctx, url).(*fakeHeadlessCreation)
		return observedCreation{c, cef.PageMetadata{Address: "https://observed.test/landed", Title: "Observed",
			AddressObserved: true, TitleObserved: true, Revision: 2}}
	}
	// The fake page has no native session to load the requested URL into; its observed metadata stands for the load.
	pool.navigate = func(context.Context, headlessCreation, cef.AgentCreationObservation, string) error { return nil }
	page := pool.page
	pool.page = func(c headlessCreation, o cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage {
		if observed, ok := c.(observedCreation); ok {
			c = observed.fakeHeadlessCreation
		}
		return page(c, o, owner)
	}
	t.Cleanup(func() {
		native.mu.Lock()
		creations := append([]*fakeHeadlessCreation(nil), native.creations...)
		native.mu.Unlock()
		for _, c := range creations {
			select {
			case <-c.settled:
			default:
				c.settle(nil)
			}
			c.retire()
			c.exitPump()
		}
	})
	return native, pool, ports
}

// liveCall is one operation of a connected session: its context carries the
// operation's identity and lifetime, as browserMCPServer stamps each call.
func liveCall() (context.Context, func()) {
	done := make(chan struct{})
	var once sync.Once
	return tools.WithExecutionContext(context.Background(), tools.ExecutionContext{OperationID: seam.NewOpaqueID(), OperationDone: done}),
		func() { once.Do(func() { close(done) }) }
}

func bounded() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

// openSession reserves and publishes one session's first page.
func openSession(t *testing.T, native *fakeHeadlessNative, pool *headlessBrowsers) (*headlessLease, context.Context, context.CancelFunc) {
	t.Helper()
	client, disconnect := context.WithCancel(context.Background())
	t.Cleanup(disconnect)
	lease, err := pool.reserve(seam.NewOpaqueID(), client)
	if err != nil {
		t.Fatalf("session reserve: %v", err)
	}
	if native.manual {
		select {
		case c := <-native.opened:
			c.settle(nil)
		case <-time.After(5 * time.Second):
			t.Fatal("first page creation was not started")
		}
	}
	call, _ := liveCall()
	ctx, cancel := context.WithTimeout(call, 5*time.Second)
	defer cancel()
	if _, err := pool.waitLease(ctx, lease); err != nil {
		t.Fatalf("session first page: %v", err)
	}
	return lease, call, disconnect
}

func wantClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not happen within 5 s", what)
	}
}

// A sibling opens only from a live page of the same session,
// in that page's creation, and reports the observed address and title rather
// than the requested URL; a foreign page or an ended owner is refused with no
// creation started.
func TestHeadlessPoolNativePagesSiblingOfSameSessionOnly(t *testing.T) {
	native, pool, ports := newSiblingPool(t, false)
	a, callA, disconnectA := openSession(t, native, pool)
	sib, err := pool.openSibling(callA, a, nil, "https://requested.invalid/tab")
	if err != nil {
		t.Fatalf("same-session sibling refused: %v", err)
	}
	if ports.count() != 1 || ports.call(0).parent != a.creation || ports.call(0).url != "https://requested.invalid/tab" {
		t.Fatalf("sibling port calls %+v, want one from the session's first page", ports.calls)
	}
	ctx, cancel := bounded()
	defer cancel()
	page, err := pool.waitSibling(ctx, sib)
	if err != nil {
		t.Fatalf("sibling did not publish: %v", err)
	}
	if got := page.metadata(); got.Address != "https://observed.test/landed" || got.Title != "Observed" || page.host == nil {
		t.Fatalf("sibling page reports %+v, want the observed address and title beside its host", got)
	}
	nested, err := pool.openSibling(callA, a, sib, "https://requested.invalid/nested")
	if err != nil || ports.count() != 2 || ports.call(1).parent != sib.creation {
		t.Fatalf("sibling of a sibling: err %v, calls %d, want one from the sibling's creation", err, ports.count())
	}

	b, callB, _ := openSession(t, native, pool)
	if _, err := pool.openSibling(callB, b, sib, "https://requested.invalid/foreign"); err == nil || !strings.Contains(err.Error(), "another owner") {
		t.Fatalf("foreign parent: %v, want a refusal naming the other owner", err)
	}
	retiring, err := pool.openSibling(callB, b, nil, "https://requested.invalid/retiring")
	if err != nil {
		t.Fatalf("second session's sibling refused: %v", err)
	}
	wantClosed(t, retiring.ready, "the second session's sibling publication")
	retiring.creation.(observedCreation).retire()
	if _, err := pool.waitSibling(ctx, retiring); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("a wait on a natively retired sibling returned %v, want the retired refusal", err)
	}
	endedCall, endCall := liveCall()
	endCall()
	if _, err := pool.openSibling(endedCall, b, nil, "https://requested.invalid/ended-call"); err == nil || !strings.Contains(err.Error(), "calling operation has ended") {
		t.Fatalf("ended call: %v, want a refusal naming the ended operation", err)
	}
	disconnectA()
	if _, err := pool.waitSibling(ctx, sib); err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Fatalf("a wait after the owner disconnected returned %v, want the disconnect refusal", err)
	}
	if _, err := pool.openSibling(callA, a, nil, "https://requested.invalid/ended"); err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Fatalf("ended owner: %v, want a refusal naming the disconnect", err)
	}
	if ports.count() != 3 {
		t.Fatalf("refused siblings started %d creations, want none", ports.count()-3)
	}
	wantClosed(t, sib.released, "the disconnected session's sibling retirement")
	wantClosed(t, nested.released, "the disconnected session's nested sibling retirement")
}

// A sibling is charged to the shared eight-page bound from open until
// its exact native retirement and its page pump have both been joined; a
// waiter's timeout and a close request free nothing.
func TestHeadlessPoolNativePagesCapacityHeldUntilRetirementAndPumpJoin(t *testing.T) {
	native, pool, _ := newSiblingPool(t, true)
	a, callA, _ := openSession(t, native, pool)
	sib, err := pool.openSibling(callA, a, nil, "https://requested.invalid/tab")
	if err != nil {
		t.Fatalf("sibling refused: %v", err)
	}
	creation := sib.creation.(observedCreation).fakeHeadlessCreation
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pool.waitSibling(expired, sib); err == nil {
		t.Fatal("an expired wait returned a page")
	}
	for i := 0; i < headlessMaxBrowsers-2; i++ {
		if _, err := pool.reserve(seam.NewOpaqueID(), context.Background()); err != nil {
			t.Fatalf("reserve %d of the remaining capacity: %v", i+1, err)
		}
	}
	full := func(stage string) {
		t.Helper()
		if _, err := pool.reserve(seam.NewOpaqueID(), context.Background()); err == nil || !strings.Contains(err.Error(), "reservations") {
			t.Fatalf("%s: a ninth page was admitted (%v), want the pool full", stage, err)
		}
		if _, err := pool.openSibling(callA, a, nil, "https://requested.invalid/over"); err == nil || !strings.Contains(err.Error(), "reservations") {
			t.Fatalf("%s: a ninth sibling was admitted (%v), want the pool full", stage, err)
		}
	}
	full("after the waiter's timeout")
	creation.settle(nil)
	wantClosed(t, sib.ready, "sibling publication")
	pool.closeSibling(sib)
	if _, err := pool.waitSibling(context.Background(), sib); err == nil || !strings.Contains(err.Error(), "closing") {
		t.Fatalf("a wait right after closeSibling returned %v, want the closing refusal", err)
	}
	wantClosed(t, creation.abandoned, "the closed sibling's abandon")
	full("after the close request")
	creation.retire()
	full("after native retirement, before the page pump joined")
	creation.exitPump()
	wantClosed(t, sib.released, "sibling release after retirement and pump join")
	if _, err := pool.reserve(seam.NewOpaqueID(), context.Background()); err != nil {
		t.Fatalf("after the sibling retired its capacity is still charged: %v", err)
	}
}
