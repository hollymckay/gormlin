package main

// browser_mcp_call.go covers browser tool calls.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// browserMCPNavigationTarget admits a navigate only to an absolute http or
// https URL with a host, or to about:blank. It reads the arguments as a map,
// as the family does, so both decide on the same keys. This is a preflight of
// the destination: redirects, subresources and DNS at connect time are not checked.
func browserMCPNavigationTarget(arguments json.RawMessage) error {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &args); err != nil {
		return errors.New("browser MCP: arguments must be a JSON object")
	}
	var action string
	_ = json.Unmarshal(args["action"], &action)
	if action != "navigate" {
		if _, supplied := args["url"]; !supplied {
			return nil
		}
		if action == "new_tab" {
			return errors.New("new_tab takes no url; call navigate with the returned tab_id")
		}
		return errors.New("browser MCP: only navigate takes a url")
	}
	var target string
	if err := json.Unmarshal(args["url"], &target); err != nil {
		return errors.New("browser MCP: navigate needs url as a string")
	}
	if target == "about:blank" {
		return nil
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return errors.New("browser MCP: navigate accepts only an absolute http or https URL with a host, or about:blank")
	}
	return nil
}

// browserMCPText is a text-only call result.
func browserMCPText(text string, isError bool) browserMCPCallResult {
	return browserMCPCallResult{Content: []browserMCPContent{{Type: tools.BlockTypeText, Text: text}}, IsError: isError}
}

// call answers one browser call. A screenshot runs under one deadline that
// starts here, before dispatch, and ends after resolution: when it passes the
// call is answered as undelivered whether or not the worker or the resolver
// has returned, and a result received at or after it is refused, so no image
// is emitted late. A worker that outlives its reply keeps the tab's one
// screenshot slot, and a screenshot arriving meanwhile is refused undispatched.
// Every other action is bounded by the server's stop alone.
func (s *browserMCPServer) call(ctx context.Context, arguments json.RawMessage) (answer browserMCPCallResult) {
	defer func() {
		if s.notices == nil {
			return
		}
		for _, text := range s.notices(browserMCPCallTab(arguments), !answer.IsError) {
			answer.Content = append(answer.Content, browserMCPContent{Type: tools.BlockTypeText, Text: text})
		}
	}()
	if s.missing != nil {
		return browserMCPText(s.missing.Error(), true)
	}
	if browserMCPAction(arguments) != "screenshot" {
		return s.dispatch(ctx, arguments, false)
	}
	tab := browserMCPCallTab(arguments)
	if _, busy := s.screenshot.LoadOrStore(tab, struct{}{}); busy {
		return browserMCPText(browserMCPScreenshotBusy, true)
	}
	ctx, cancel := context.WithTimeout(ctx, browserMCPResolveTimeout)
	defer cancel()
	done := make(chan browserMCPCallResult, 1)
	go func() {
		result := s.dispatch(ctx, arguments, true)
		s.screenshot.Delete(tab)
		done <- result
	}()
	select {
	case result := <-done:
		// The clock is read too: the select may take a result that became ready with the deadline, and cancellation is observable only after the deadline's timer has run.
		if deadline, ok := ctx.Deadline(); ctx.Err() != nil || (ok && !time.Now().Before(deadline)) {
			return browserMCPText(browserMCPUndelivered, true)
		}
		return result
	case <-ctx.Done():
		return browserMCPText(browserMCPUndelivered, true)
	}
}

// dispatch runs one call on the worker under this face's fixed authority: the
// origin, the agent and the Project tier are stamped here, and the operation
// is new each time. Its lifetime ends when the registry returns, on success or
// error and before any resolution, so no operation outlives its dispatch and a
// stalled resolver holds none; a reply sent at the deadline does not end it.
// The page belongs to the connection's session, not to the operation. Only a
// screenshot that succeeded and was not withheld is resolved; every other
// result goes out as its text.
func (s *browserMCPServer) dispatch(ctx context.Context, arguments json.RawMessage, screenshot bool) (answer browserMCPCallResult) {
	// Refuse local URLs before the registry can resolve a file path or include it in a tier refusal.
	if err := browserMCPNavigationTarget(arguments); err != nil {
		return browserMCPText(err.Error(), true)
	}
	var notice tabPopup
	ctx = context.WithValue(ctx, tabPopupKey{}, &notice)
	defer func() {
		if notice.source != nil && notice.source.takePopups() != 0 {
			answer.Content = append(answer.Content, browserMCPContent{Type: tools.BlockTypeText,
				Text: "this page tried to open a new window, which this browser blocks; open its address with new_tab and navigate"})
		}
	}()
	settled := make(chan struct{})
	tier := seam.ResolvedPermissionTier{Tier: seam.PermissionTierProject}
	ctx = tools.WithOrigin(ctx, tools.Origin{Kind: browserMCPIdentity, ID: browserMCPIdentity, PermissionTier: tier})
	ctx = tools.WithExecutionContext(ctx, tools.ExecutionContext{OperationID: seam.NewOpaqueID(),
		StandingAgentID: browserMCPIdentity, PermissionTier: tier, OperationDone: settled})
	if s.takeover != nil {
		ctx = browsertools.WithTakeover(ctx, s.requestTakeover)
	}
	result, err := s.registry.Run(ctx, tools.ToolCall{ID: string(seam.NewOpaqueID()), Name: browsertools.FamilyName, Arguments: arguments})
	close(settled)
	if err != nil {
		return browserMCPText(err.Error(), true)
	}
	if !screenshot || result.IsError || (result.Failure != nil && result.Failure.Withheld != nil) {
		return browserMCPText(result.Content, result.IsError)
	}
	resolver, ok := s.resolver.(browserMCPScreenshotResolver)
	if !ok {
		return browserMCPText("browser MCP: screenshot delivery is unavailable in this build", true)
	}
	if ctx.Err() != nil { // the deadline passed during dispatch: the call is already answered, so nothing is read back
		return browserMCPText(browserMCPUndelivered, true)
	}
	resolved, err := resolver.resolveScreenshot(ctx, s.store, result)
	if err != nil {
		return browserMCPText(browserMCPUndelivered, true)
	}
	return browserMCPScreenshot(resolved)
}

// browserMCPAction is the action the family dispatches on; "" when the arguments name none as a string.
// It decodes a map and then the action, as internal/tools/family_mount.go#familyState.dispatch does, because a struct decode disagrees on duplicate or case-folded keys and a captured screenshot would go out unresolved.
func browserMCPAction(arguments json.RawMessage) string {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &args); err != nil {
		return ""
	}
	var action string
	if err := json.Unmarshal(args["action"], &action); err != nil {
		return ""
	}
	return action
}

// browserMCPScreenshot encodes a resolved screenshot. Anything short of JPEG
// images with bytes is a text-only error that carries no cause, URI or path.
func browserMCPScreenshot(resolved tools.ToolResult) browserMCPCallResult {
	if resolved.IsError {
		return browserMCPText(browserMCPUndelivered, true)
	}
	var content []browserMCPContent
	images := 0
	for _, block := range resolved.Blocks {
		if block.Type != tools.BlockTypeImage {
			content = append(content, browserMCPContent{Type: tools.BlockTypeText, Text: block.Text})
			continue
		}
		if len(block.Data) == 0 || block.MediaType != browserMCPScreenshotMIME {
			return browserMCPText(browserMCPUndelivered, true)
		}
		if block.Text != "" { // the untrusted-content note the family put on the image
			content = append(content, browserMCPContent{Type: tools.BlockTypeText, Text: block.Text})
		}
		content = append(content, browserMCPContent{Type: tools.BlockTypeImage, Data: block.Data, MIMEType: browserMCPScreenshotMIME})
		images++
	}
	if images == 0 {
		return browserMCPText(browserMCPUndelivered, true)
	}
	return browserMCPCallResult{Content: content}
}

// settle waits for one call until stop closes; then the call's context is
// cancelled and it is answered as unsettled, so the host's shutdown is never
// held by a call that does not return.
func (s *browserMCPServer) settle(ctx context.Context, stop <-chan struct{}, call func(context.Context) browserMCPCallResult) browserMCPCallResult {
	unsettled := func() browserMCPCallResult {
		return browserMCPText(fmt.Sprintf("browser MCP: the call did not settle within %s of the server stopping", browserMCPSettleTimeout), true)
	}
	select {
	case <-stop:
		return unsettled()
	default:
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan browserMCPCallResult, 1)
	go func() { result <- call(callCtx) }()
	select {
	case r := <-result:
		return r
	case <-stop:
		return unsettled()
	}
}
