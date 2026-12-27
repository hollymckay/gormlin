package main

// browser_mcp_result_dispatch_test.go covers dispatch refusal propagation.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// countingBrowserMCPResolver counts the server's resolver calls and passes each to the adapter, so a call it should not make shows even when the wire looks the same.
type countingBrowserMCPResolver struct{ calls atomic.Int32 }

func (c *countingBrowserMCPResolver) resolveScreenshot(ctx context.Context, store *objects.Store, result tools.ToolResult) (tools.ToolResult, error) {
	c.calls.Add(1)
	if inner := browserMCPResolverOf(browserMCPResultAdapter{}); inner != nil {
		return inner.resolveScreenshot(ctx, store, result)
	}
	return tools.ToolResult{}, errors.New("no adapter")
}

// A refused, withheld or failed screenshot and a
// non-screenshot action never reach the object store, and their reply is the
// original text and error flag with no image.
func TestBrowserMCPResultPreservesDispatchRefusal(t *testing.T) {
	store := browserMCPResultStore(t, 0)
	shot, _ := browserMCPProducerShot(t, store, browserMCPResultJPEG(t))
	withImage := func(text string, isError bool) tools.ToolResult {
		result := tools.TextResult(text)
		result.IsError = isError
		result.Blocks = append(result.Blocks, shot.Blocks[1])
		return result
	}
	withheld := withImage("the tab turned private; the screenshot was withheld", false)
	withheld.Failure = &tools.Failure{Kind: tools.FailureTool, Withheld: &seam.Cause{Code: "private_tab"}}
	cases := map[string]struct {
		arguments string
		result    tools.ToolResult
		err       error
		wantText  string
		wantError bool
	}{
		"dispatch error": {arguments: `{"action":"screenshot"}`, err: errors.New("fixture dispatch failed"),
			wantText: "fixture dispatch failed", wantError: true},
		"is-error result": {arguments: `{"action":"screenshot"}`, result: withImage("secure tab: screenshot refused", true),
			wantText: "secure tab: screenshot refused", wantError: true},
		"withheld result": {arguments: `{"action":"screenshot"}`, result: withheld,
			wantText: "the tab turned private; the screenshot was withheld"},
		"non-screenshot result": {arguments: `{"action":"read_page"}`, result: withImage("page text", false),
			wantText: "page text"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			spy := &countingBrowserMCPResolver{}
			server := browserMCPResultServer(store, spy, func(context.Context, tools.ToolCall) (tools.ToolResult, error) {
				return c.result, c.err
			})
			reply := browserMCPResultCall(t, server, c.arguments)
			if calls := spy.calls.Load(); calls != 0 {
				t.Errorf("resolver ran %d times, want 0", calls)
			}
			content := reply.Result.Content
			if len(content) != 1 || content[0].Type != "text" || content[0].Data != nil || reply.Result.IsError != c.wantError {
				t.Fatalf("reply %s, want one text item with isError=%v", browserMCPReplyShape(reply), c.wantError)
			}
			if c.err != nil && !strings.Contains(content[0].Text, c.wantText) || c.err == nil && content[0].Text != c.wantText {
				t.Errorf("reply text is %d bytes (contains the original %v), want the original %d-byte text", len(content[0].Text), strings.Contains(content[0].Text, c.wantText), len(c.wantText))
			}
		})
	}
}
