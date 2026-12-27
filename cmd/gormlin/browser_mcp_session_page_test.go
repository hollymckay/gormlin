package main

// browser_mcp_session_page_test.go covers fake page operations.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// fakeHeadlessPage is the created page's host and DOM ports. Its one working
// action is evaluate: a script "key=value" writes the page's state, and every
// script answers the page's serial with all of that state.
type fakeHeadlessPage struct{ c *fakeHeadlessCreation }

func (p fakeHeadlessPage) document(context.Context) (browsertools.DocumentIdentity, error) {
	return browsertools.DocumentIdentity{URL: headlessBlankPage, Document: fmt.Sprint(p.c.serial), ObservedAt: time.Now()}, nil
}

func (p fakeHeadlessPage) takePopups() uint64 { return p.c.popups.Swap(0) }

func (p fakeHeadlessPage) Evaluate(ctx context.Context, _ *seam.BrowserReadContext, script string) (dom.Evaluation, error) {
	c := p.c
	c.mu.Lock()
	c.calls = append(c.calls, fakeHeadlessCall{ctx: ctx, execution: tools.ExecutionContextFrom(ctx), abandons: c.abandons.Load()})
	if key, value, ok := strings.Cut(script, "="); ok {
		c.state[key] = value
	}
	value := fmt.Sprintf("page%d %v", c.serial, c.state)
	hook := c.inEvaluate
	c.mu.Unlock()
	if hook != nil {
		hook(ctx)
		if err := ctx.Err(); err != nil { // a native wait ends with its context
			return dom.Evaluation{}, err
		}
	}
	return dom.Evaluation{Type: "string", Value: value}, nil
}

// navigate is the page's navigation port: an https URL is issued and observed
// with the page's serial as its title; any other scheme is refused, as the browser MCP face's egress policy refuses it.
func (p fakeHeadlessPage) navigate(_ context.Context, action, url string) seam.BrowserNavigationReceipt {
	r := seam.BrowserNavigationReceipt{Action: action, RequestedURL: url, Outcome: "rejected", Completion: "not_confirmed",
		Association: "not_correlated"}
	if !strings.HasPrefix(url, "https://") {
		r.ErrorCode, r.Error = "egress_denied", "the fake page navigates only to https URLs"
		return r
	}
	r.Outcome, r.EffectStarted = "issued", true
	r.ObservedState.URL, r.ObservedState.Title = url, fmt.Sprintf("page%d", p.c.serial)
	return r
}

func (fakeHeadlessPage) SelectOption(context.Context, *seam.BrowserReadContext, string, string, string, string) (dom.OptionSelection, error) {
	return dom.OptionSelection{}, nil
}

func (fakeHeadlessPage) Snapshot(context.Context) ([]browsertools.SnapshotElement, error) {
	return nil, nil
}

func (fakeHeadlessPage) Text(context.Context) (string, error) { return "", nil }
func (fakeHeadlessPage) ResolveTarget(context.Context, string) (browsertools.Target, error) {
	return browsertools.Target{}, nil
}

func (fakeHeadlessPage) Navigate(context.Context, string) error             { return nil }
func (fakeHeadlessPage) Back(context.Context) error                         { return nil }
func (fakeHeadlessPage) Forward(context.Context) error                      { return nil }
func (fakeHeadlessPage) Reload(context.Context) error                       { return nil }
func (fakeHeadlessPage) Eval(context.Context, string) (string, error)       { return "", nil }
func (fakeHeadlessPage) MouseMove(context.Context, float64, float64) error  { return nil }
func (fakeHeadlessPage) MouseClick(context.Context, float64, float64) error { return nil }
func (fakeHeadlessPage) MouseWheel(context.Context, float64, float64, float64, float64) error {
	return nil
}

func (fakeHeadlessPage) Key(context.Context, browsertools.KeyEvent) error { return nil }
func (fakeHeadlessPage) Events() <-chan browsertools.HostEvent            { return nil }
func (fakeHeadlessPage) HWND() uintptr                                    { return 0 }

func (fakeHeadlessPage) Capture(context.Context) (capture.Result, error) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		return capture.Result{}, err
	}
	return capture.Result{PNG: encoded.Bytes(), Width: 2, Height: 2}, nil
}
