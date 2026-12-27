package main

// browser_mcp_session_native_test.go covers native creation fixtures.

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// fakeHeadlessNative stands in for the CEF host's windowless creation, which
// needs the CEF library. Each open is one page with its own state, as
// shim_fetch_browser.c#create_windowless gives each browser a fresh request context.
type fakeHeadlessNative struct {
	manual bool // the test settles, retires and ends the pump of each creation itself

	mu        sync.Mutex
	creations []*fakeHeadlessCreation
	pages     int
	opened    chan *fakeHeadlessCreation // one per open, for a rendezvous
}

// fakeHeadlessCall is what the page saw of one evaluate.
type fakeHeadlessCall struct {
	ctx       context.Context
	execution tools.ExecutionContext
	abandons  int32 // the creation's abandon count when the call ran
}

type fakeHeadlessCreation struct {
	native    *fakeHeadlessNative
	serial    int
	ctx       context.Context // what the creation was started under
	settled   chan struct{}
	err       error // set before settled closes
	abandons  atomic.Int32
	popups    atomic.Uint64
	abandoned chan struct{}
	retired   chan struct{}
	pump      chan struct{}
	asked     chan struct{} // one token per Retired call, so a test can tell the cleanup owner has passed its abandon
	once      struct{ abandon, retire, pump sync.Once }

	mu         sync.Mutex
	state      map[string]string // the page's and the profile's
	calls      []fakeHeadlessCall
	inEvaluate func(context.Context) // runs inside an evaluate, where native input would be queued
}

func newFakeHeadlessPool(t *testing.T) (*fakeHeadlessNative, *headlessBrowsers) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	native := &fakeHeadlessNative{opened: make(chan *fakeHeadlessCreation, 2*headlessMaxBrowsers)}
	pool := newHeadlessBrowsers(nil, browserMCPWiring(log), &objects.Store{Root: t.TempDir()}, log)
	pool.open, pool.page = native.open, native.page
	pool.sibling = func(ctx context.Context, _ headlessCreation, url string) headlessCreation {
		return pool.open(ctx, url)
	}
	// Fake tickets need the recording hook before either page can navigate.
	recordWebAuthnPages(pool)
	return native, pool
}

func (n *fakeHeadlessNative) open(ctx context.Context, _ string) headlessCreation {
	c := &fakeHeadlessCreation{native: n, ctx: ctx, settled: make(chan struct{}), abandoned: make(chan struct{}),
		retired: make(chan struct{}), pump: make(chan struct{}), asked: make(chan struct{}, 8), state: map[string]string{}}
	n.mu.Lock()
	n.creations = append(n.creations, c)
	c.serial = len(n.creations)
	n.mu.Unlock()
	if !n.manual {
		c.settle(nil)
	}
	n.opened <- c
	return c
}

func (n *fakeHeadlessNative) page(creation headlessCreation, _ cef.AgentCreationObservation, _ seam.OpaqueID) headlessPage {
	c := creation.(*fakeHeadlessCreation)
	n.mu.Lock()
	n.pages++
	n.mu.Unlock()
	return headlessPage{navigation: fakeHeadlessPage{c}.navigate, host: fakeHeadlessPage{c}, dom: fakeHeadlessPage{c},
		document: fakeHeadlessPage{c}.document, alive: func() error { return nil }, retired: c.pump, handle: cef.Handle(c.serial)}
}

// counts is how many creations were started and how many pages were published.
func (n *fakeHeadlessNative) counts() (creations, pages int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.creations), n.pages
}

func (n *fakeHeadlessNative) creation(i int) *fakeHeadlessCreation {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.creations[i]
}

// settle ends the creation: with err, or, like the native creation, with the end of the context it was started under.
func (c *fakeHeadlessCreation) settle(err error) {
	if err == nil {
		err = c.ctx.Err()
	}
	c.err = err
	close(c.settled)
}

func (c *fakeHeadlessCreation) retire()   { c.once.retire.Do(func() { close(c.retired) }) }
func (c *fakeHeadlessCreation) exitPump() { c.once.pump.Do(func() { close(c.pump) }) }

func (c *fakeHeadlessCreation) Wait(ctx context.Context) (cef.AgentCreationObservation, error) {
	select {
	case <-c.settled:
		return cef.AgentCreationObservation{}, c.err
	case <-ctx.Done():
		return cef.AgentCreationObservation{}, ctx.Err()
	}
}

func (c *fakeHeadlessCreation) Observe() (cef.AgentCreationObservation, <-chan struct{}) {
	return cef.AgentCreationObservation{}, nil
}

func (c *fakeHeadlessCreation) Dispatch() *cef.DispatchTicket { return nil }

func (c *fakeHeadlessCreation) Abandon() {
	c.abandons.Add(1)
	c.once.abandon.Do(func() { close(c.abandoned) })
	if !c.native.manual {
		c.retire()
		c.exitPump()
	}
}

func (c *fakeHeadlessCreation) Retired() <-chan struct{} {
	select {
	case c.asked <- struct{}{}:
	default:
	}
	return c.retired
}
