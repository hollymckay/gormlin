package main

// browser_mcp_totp_fill.go covers document-bound authenticator input.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// fill types the account's current code into selector; the field is never read back.
func (v *browserMCPTOTPView) fill(ctx context.Context, tab *browserMCPTab, call tools.ToolCall) (tools.ToolResult, error) {
	var args struct {
		Selector, Label, Issuer string
		Submit                  bool
	}
	if json.Unmarshal(call.Arguments, &args) != nil || args.Selector == "" || args.Label == "" {
		return tabRefusal("fill_totp needs selector and label as strings; issuer is a string and submit true or false")
	}
	if err := tab.gate.admit(); err != nil {
		return tools.ToolResult{}, err
	}
	page, ok := tab.sib.page.dom.(browserMCPTOTPPage)
	claim := tab.sib.lease.profile
	if !ok || claim == nil {
		return tabRefusal("fill_totp needs a browser profile; nothing was typed")
	}
	// Looked at before the account, so a closed view never answers with account names.
	if refusal, shut := v.shut(ctx); !shut {
		return refusal, nil
	}
	defer v.release()
	store, err := claim.totp()
	if err != nil {
		return tools.ToolResult{}, err
	}
	handle := browserMCPTOTPHandle{Issuer: args.Issuer, Label: args.Label}
	account, err := store.lookup(handle)
	if err != nil {
		return tools.ToolResult{}, err
	}
	otp, err := parseBrowserMCPOTPAuth(account.URI)
	if err != nil {
		return tools.ToolResult{}, err
	}
	document, err := page.Document(ctx)
	if err != nil {
		return tabRefusal("the page could not be read, so nothing was typed; call fill_totp again")
	}
	if err := account.fillOrigin(document.Origin); err != nil {
		return tools.ToolResult{}, err
	}
	now := v.now()
	counter := now.Unix() / otp.period
	wait := time.Unix((counter+1)*otp.period, 0).Sub(now)
	if wait < browserMCPTOTPMinLeft {
		counter++
	} else {
		wait = 0
	}
	handle = browserMCPTOTPHandle{Issuer: account.Issuer, Label: account.Label}
	if last, used := v.last[handle]; used && counter <= last {
		return tabRefusal(fmt.Sprintf("this account's code was already used for this period; nothing was typed; retry in %d s",
			browserMCPTOTPSeconds(time.Unix((last+1)*otp.period, 0).Sub(now))))
	}
	// The view stays closed until the period after the code's own has ended.
	end := (counter + 2) * otp.period
	left := time.Unix(end, 0).Sub(now) - wait
	if wait > 0 {
		select {
		case <-v.after(wait):
		case <-ctx.Done():
			return tools.ToolResult{}, ctx.Err()
		}
	}
	// An unconfirmed account may not be on disk yet, while the site already holds its key.
	if !account.Confirmed && store.trial() != nil {
		return tabRefusal("this account is not yet safe from a power cut, so nothing was typed; call fill_totp again, and if it stays so, tell the user")
	}
	if err := v.store(claim, end); err != nil {
		return tabRefusal("the profile could not record that the browser is closed, so nothing was typed")
	}
	v.closeUntil(v.mono().Add(left))
	var answer <-chan time.Time
	if args.Submit {
		answer = v.after(browserMCPTOTPSubmitAnswer)
	}
	outcome := page.Fill(ctx, document, args.Selector, otp.code(time.Unix(counter*otp.period, 0)))
	switch outcome {
	case "stale_context", "bad_selector", "not_found", "not_text_field", "disabled", "read_only", "too_large":
		// Nothing was typed. A file that stays only closes the next connection for this code's time.
		_ = v.store(claim, 0)
		v.closeUntil(time.Time{})
	default:
		v.last[handle] = counter
	}
	typed := outcome == "placed" || outcome == "changed_by_page"
	if typed && args.Submit {
		v.finish(ctx, answer, func(step context.Context) {
			browserMCPTOTPSubmit(step, tab.sib.page, document, args.Selector)
		})
	}
	body, err := json.Marshal(map[string]any{"action": browserMCPFillTOTP, "outcome": outcome, "issuer": account.Issuer, "label": account.Label, "confirmed": account.Confirmed})
	return tools.ToolResult{Content: string(body), IsError: !typed}, err
}

// browserMCPTOTPSubmit clicks the filled field and presses Enter, both pinned to document. It reports nothing: a
// page may already have gone on, and whether a selector still matches after a fill can depend on the code.
func browserMCPTOTPSubmit(ctx context.Context, page headlessPage, document browsertools.FillDocument, selector string) {
	target, err := page.dom.ResolveTarget(ctx, selector)
	if err != nil || target.Context != document.Context || (target.Hazard != "" && target.Hazard != "combobox") {
		return
	}
	input := seam.WithBrowserInputContext(ctx, document.Context)
	x, y := target.Rect.Center()
	if page.host.MouseMove(input, x, y) != nil || page.host.MouseClick(input, x, y) != nil {
		return
	}
	_ = page.host.Key(input, browsertools.KeyEvent{IsEnter: true})
}
