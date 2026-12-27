//go:build linux

package main

// browser_mcp_totp_action_page_test.go covers authenticator page fixtures.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// The invented seed is RFC 4226's, so counter 1 (unix 30) is 287082 and counter 2 (unix 60) is 359152.
const (
	totpSeed   = "12345678901234567890"
	totpSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	totpSite   = "https://site.test"
	totpFill   = `{"action":"fill_totp","selector":"#code","label":"x"}`
	totpClosed = "after a TOTP fill"
)

// totpShown is what the fake page shows everywhere once it was filled.
const totpShown = "287082 287 082 287-082 " + totpSecret

// totpFake is the one site behind every fake page.
type totpFake struct {
	mu       sync.Mutex
	origin   string
	document int
	outcome  string // the fill's outcome; "" is placed
	typed    []string
	enters   int
	popup    bool // a hit click opens a popup
	gone     bool // the page goes on by itself once filled
	between  func()
	typing   func() // runs as a code is typed
	capture  func()
	clock    *totpClock
	slow     time.Duration  // what a hit click takes on the test's clock
	popups   *atomic.Uint64 // of the tab last resolved on
}

func (s *totpFake) pin() seam.BrowserReadContext {
	return seam.BrowserReadContext{BrowserID: 7, FrameID: "f", RendererID: "r", ContextID: strconv.Itoa(s.document)}
}

func (s *totpFake) typedNow() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.typed, ",")
}

type totpPage struct {
	fakeHeadlessPage
	s *totpFake
}

func (p totpPage) Document(context.Context) (browsertools.FillDocument, error) {
	p.s.mu.Lock()
	document := browsertools.FillDocument{Context: p.s.pin(), Origin: p.s.origin}
	between := p.s.between
	p.s.mu.Unlock()
	if between != nil {
		between()
	}
	return document, nil
}

func (p totpPage) Fill(_ context.Context, document browsertools.FillDocument, _, text string) string {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	if document.Context != p.s.pin() {
		return "stale_context"
	}
	if p.s.outcome != "" {
		return p.s.outcome
	}
	if p.s.typing != nil {
		p.s.typing()
	}
	p.s.typed = append(p.s.typed, text)
	if p.s.gone {
		p.s.document++
	}
	return "placed"
}

func (p totpPage) ResolveTarget(_ context.Context, selector string) (browsertools.Target, error) {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	if selector == "#panic" {
		panic(totpShown)
	}
	if selector == "#miss" {
		p.s.clock.act(p.s.clock.clicked)
		p.s.clock.act(p.s.clock.entered)
		return browsertools.Target{}, errors.New("no match on " + totpShown)
	}
	p.s.popups = &p.c.popups
	if p.s.gone {
		p.s.clock.act(p.s.clock.entered) // submit stops here: the page has gone on
	}
	if p.s.popup {
		p.c.popups.Add(1)
	}
	return browsertools.Target{Context: p.s.pin(), URL: totpSite + "/?c=" + totpShown, Title: totpShown}, nil
}

func (p totpPage) Key(_ context.Context, key browsertools.KeyEvent) error {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	if key.IsEnter {
		p.s.enters++
		p.s.clock.act(p.s.clock.entered)
	}
	return nil
}

func (p totpPage) MouseClick(context.Context, float64, float64) error {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	p.s.clock.mu.Lock()
	p.s.clock.at += p.s.slow
	p.s.clock.mu.Unlock()
	p.s.clock.act(p.s.clock.clicked)
	return nil
}

func (p totpPage) Capture(ctx context.Context) (capture.Result, error) {
	p.s.mu.Lock()
	hook := p.s.capture
	p.s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return p.fakeHeadlessPage.Capture(ctx)
}
