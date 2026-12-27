package main

// browser_mcp_gate_page_test.go covers readable page fixtures.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/dom"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// readableFixtureText is the whole-page text the gate fixture's reader serves.
const readableFixtureText = "gate fixture page body"

// readableFakePage adds the whole-page reader to the session fake, because read_page refuses a DOM that is not a browsertools.SnapshotDOM.
type readableFakePage struct{ fakeHeadlessPage }

func (p readableFakePage) Document(ctx context.Context) (browsertools.FillDocument, error) {
	_, page, err := p.ExtractPage(ctx, dom.ExtractRequest{Kind: dom.ExtractKindText})
	return browsertools.FillDocument{Context: page.Context, Origin: "https://fixture.test"}, err
}

func (readableFakePage) Fill(context.Context, browsertools.FillDocument, string, string) string {
	return "unconfirmed"
}

func (p readableFakePage) SnapshotOwner(context.Context) (string, error) {
	return fmt.Sprintf("tab:%d", p.c.serial), nil
}

func (p readableFakePage) ExtractPage(_ context.Context, req dom.ExtractRequest) (string, dom.Extraction, error) {
	return fmt.Sprintf("tab:%d", p.c.serial), dom.Extraction{Kind: req.Kind, Text: readableFixtureText, URL: "https://fixture.test/",
		Context: seam.BrowserReadContext{BrowserID: int64(p.c.serial), FrameID: "f", RendererID: "r", ContextID: "c"}}, nil
}

// newReadableFakeHeadlessPool is newFakeHeadlessPool whose pages also serve read_page.
func newReadableFakeHeadlessPool(t *testing.T) (*fakeHeadlessNative, *headlessBrowsers) {
	t.Helper()
	native, pool := newFakeHeadlessPool(t)
	page := pool.page
	pool.page = func(creation headlessCreation, opened cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage {
		published := page(creation, opened, owner)
		published.dom = readableFakePage{fakeHeadlessPage{creation.(*fakeHeadlessCreation)}}
		return published
	}
	return native, pool
}

// readSucceeded reports whether a read_page answer is a success carrying the fixture's page text.
func readSucceeded(text string, isError bool) bool {
	return !isError && strings.Contains(text, readableFixtureText)
}

// captureSucceeded reports whether a screenshot answer is a success whose
// security-framed body is the family's capture metadata for the fake's 2x2 capture.
func captureSucceeded(text string, isError bool) bool {
	if isError {
		return false
	}
	_, framed, _ := strings.Cut(text, "\nBEGIN UNTRUSTED CONTENT ")
	_, body, _ := strings.Cut(framed, "\n")
	body, _, _ = strings.Cut(body, "\nEND UNTRUSTED CONTENT ")
	var meta struct {
		Action string `json:"action"`
		URI    string `json:"uri"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	return json.Unmarshal([]byte(body), &meta) == nil && meta.Action == "screenshot" && meta.URI != "" && meta.Width == 2 && meta.Height == 2
}
