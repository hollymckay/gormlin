package main

import (
	"runtime"
	"strings"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/home"
	"github.com/jeffpierce/gormlin/internal/browser/securecapture"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A secure tab whose window is not proven out of screen capture (Windows): what
// the shell is told about it, and how it closes. The shell window itself is
// capturable then, so the tab's title, icon and address stay in the host and a
// neutral label goes out instead. The operator cannot see such a page either,
// so when they close it, a question it asks is answered by that close.
// macOS and Linux withhold nothing (securecapture.Gate.IdentityShown).

const (
	secureTabNeutralTitle   = "Secure tab"
	securePopupNeutralTitle = "Secure popup"
	secureBlockedPrefix     = "Blocked in secure tab: "
)

// identityHeldLocked reports whether the shell must not receive tab's title,
// icon or address now. No host to ask is not proof. Behind a normal tab it is
// always held: the shell window goes back into screen capture there. Caller
// holds b.mu.
func (b *browserWiring) identityHeldLocked(tab *browserTabState) bool {
	return tab != nil && tab.Secure && (b.normalTabInFrontLocked() ||
		b.adapter == nil || b.adapter.host == nil || !b.adapter.host.SecureCaptureIdentityShown(tab.Handle))
}

// normalTabInFrontLocked reports whether the shell window may be captured now
// because no secure tab is on stage, on a system that withholds. Caller holds
// b.mu.
func (b *browserWiring) normalTabInFrontLocked() bool {
	active := b.activeTabLocked()
	return securecapture.Gated(runtime.GOOS) && (active == nil || !active.Secure)
}

// publishedTabLocked is out, tab's row for the shell, with the label the tab
// was saved with while its page is still deferred, and a neutral label while
// its identity is held. The saved title is overlaid on an ordinary row only,
// before any withholding, and never its address: the shell is not told an
// address the tab has not observed, and a tool row is left as observed. Each
// change of the held cause is logged once. Caller holds b.mu.
func (b *browserWiring) publishedTabLocked(tab *browserTabState, out seam.BrowserTab) seam.BrowserTab {
	if d := tab.deferred; d != nil && d.title != "" && !tab.Secure && !tab.Private {
		out.Title = d.title
	}
	cause := ""
	if b.identityHeldLocked(tab) {
		cause = "capture_protection_not_confirmed_yet"
		if b.captureWithheldHandleLocked(tab.Handle) {
			cause = "capture_protection_failed"
		} else if b.normalTabInFrontLocked() {
			cause = "normal_tab_in_front"
		}
		out.URL, out.Title, out.FaviconURL = "", secureTabNeutralTitle, ""
	}
	if cause != tab.heldCause && b.log != nil {
		logged, effect := cause, "neutral_label_published"
		if cause == "" {
			logged, effect = "capture_protection_confirmed", "real_label_published"
		}
		b.log.Info("browser.secure.tab_label", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tab.ID, "native_handle", tab.Handle, "cause", logged, "effect", effect)
	}
	tab.heldCause = cause
	return out
}

// publishedPageLocked is the active tab's address and title for the shell. Caller holds b.mu.
func (b *browserWiring) publishedPageLocked() (url, title string) {
	if b.identityHeldLocked(b.activeTabLocked()) {
		return "", secureTabNeutralTitle
	}
	return b.url, b.title
}

// publishedLoadErrorLocked is tab's load failure, without the address while its
// identity is held. Caller holds b.mu.
func (b *browserWiring) publishedLoadErrorLocked(tab *browserTabState) string {
	if tab.LoadError != "" && b.identityHeldLocked(tab) {
		return boundedBrowserCause("", tab.loadErrorCode)
	}
	return tab.LoadError
}

// publishedNavigationLocked is receipt r for the shell. The last navigation's
// receipt keeps the addresses of the tab it acted on, also after that tab
// closed, so they are left out while that tab's identity is held. Caller holds b.mu.
func (b *browserWiring) publishedNavigationLocked(r *seam.BrowserNavigationReceipt) *seam.BrowserNavigationReceipt {
	if r == nil || b.lastNavigation == nil || r.OperationID != b.lastNavigation.OperationID || !b.identityHeldLocked(b.lastNavigationTab) {
		return r
	}
	held := *r
	held.RequestedURL, held.ObservedState.URL, held.ObservedState.Title = "", "", ""
	return &held
}

// publishedPromptsLocked leaves out the permission requests, which name the
// site, of secure pages that may not be shown now; like a withheld page's
// dialogs they show again with the page (browsersecure_permission.go). Caller
// holds b.mu.
func (b *browserWiring) publishedPromptsLocked(prompts []pendingPagePrompt) []bridge.BrowserPagePermission {
	kept := make([]bridge.BrowserPagePermission, 0, len(prompts))
	held := map[uint64]string{}
	for _, p := range prompts {
		tab := b.tabByIDLocked(p.prompt.TabID)
		if !p.profile.Secure && (tab == nil || !tab.Secure) {
			kept = append(kept, p.prompt)
			continue
		}
		out, cause := b.publishedSecurePromptLocked(p)
		b.logSecurePromptLocked(p, cause)
		if cause != "" {
			held[p.requestID] = cause
		}
		if out != nil {
			kept = append(kept, *out)
		}
	}
	b.pageAccess.promptHeld = held
	return kept
}

// publishedPopupLocked is p's row for the shell, neutral until a secure
// popup's own window is proven protected, and while its opener's identity is
// held, since the shell window that draws the row is capturable then. Caller
// holds b.mu.
func (b *browserWiring) publishedPopupLocked(p openPopup) bridge.BrowserPopup {
	out := p.BrowserPopup
	if b.identityHeldLocked(b.tabs[p.opener]) || (p.context == cef.SecureContext && !b.popupProtectedLocked(int(p.ID))) {
		out.URL, out.Title = "", securePopupNeutralTitle
	}
	return out
}

// publishedSecureStatusLocked is secureStatus, with the blocked site left out
// of the notice of a tab whose identity is held. The retained notice loses it
// too, since it outlives the tab. Caller holds b.mu.
func (b *browserWiring) publishedSecureStatusLocked() *seam.BrowserSecureStatus {
	s := &b.secure
	s.mu.Lock()
	if n := s.notice; n != nil && strings.HasPrefix(n.Message, secureBlockedPrefix) && b.identityHeldLocked(b.tabByIDLocked(n.TabID)) {
		n.Message = secureBlockedPrefix + home.SecureBlockReason(n.Code)
	}
	s.mu.Unlock()
	return b.secureStatus()
}

// withheldCloseCauseLocked says how the operator is closing handle's tab: by
// closing the tab, or the window or Gormlin with it. "" when they are not, so a
// navigation or the page itself is asking. Caller holds b.mu.
func (b *browserWiring) withheldCloseCauseLocked(handle cef.Handle) string {
	if b.shuttingDown || b.quitAsking() {
		return "application_closing"
	}
	req := b.tabCloses[handle]
	if req != nil && !req.terminal && req.purpose == tabClosePage && req.source == "operator_close" {
		return "operator_closed_tab"
	}
	return ""
}

// answerWithheldDialogs answers the dialogs handle's page already waits in when
// the operator is closing it while it is withheld: Leave to a leave question,
// dismiss to any other, since none of them is on screen to be answered. It does
// nothing for a page that is shown or not being closed, nor for the tab's
// popups, which are pages of their own.
func (b *browserWiring) answerWithheldDialogs(handle cef.Handle) {
	b.mu.Lock()
	tab := b.tabs[handle]
	cause := ""
	if tab != nil && tab.Secure && b.captureWithheldHandleLocked(handle) {
		cause = b.withheldCloseCauseLocked(handle)
	}
	var waiting []pendingJSDialog
	if cause != "" {
		for _, d := range b.pageAccess.dialogs {
			if d.handle == handle && d.popupID == 0 {
				waiting = append(waiting, d)
			}
		}
	}
	b.mu.Unlock()
	for _, d := range waiting {
		leave := d.dialog.Kind == seam.BrowserJSDialogBeforeUnload && !d.dialog.Reload
		_, _, err := b.answerJSDialog(d.dialog.ID, leave, "", "withheld_close")
		b.logWithheldAnswer(d.dialogID, handle, 0, d.dialog.TabID, string(d.dialog.Kind), cause, leave, err)
	}
}

func (b *browserWiring) logWithheldAnswer(dialogID uint64, handle cef.Handle, popupID int, tabID, kind, cause string, leave bool, err error) {
	args := []any{"module", string(seam.ModuleBrowser), "receipt", true, "tab_id", tabID, "native_handle", handle,
		"dialog_id", dialogID, "kind", kind, "cause", cause, "leave", leave}
	page := "tab"
	if popupID != 0 { // tab_id and native_handle are its opener's
		page, args = "popup", append(args, "popup_browser_id", popupID)
	}
	if err != nil {
		b.log.Warn("browser.secure.withheld_close", append(args, "effect", "dialog_not_answered_"+page+"_may_stay_open", "error", err)...)
		return
	}
	b.log.Info("browser.secure.withheld_close", append(args, "effect", "dialog_answered_"+page+"_closes")...)
}
