package main

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/origin"
	"github.com/jeffpierce/gormlin/internal/browser/securecapture"
	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
)

// maxPagePrompts bounds requests waiting on the operator; the shim table holds 64.
const maxPagePrompts = 64

type pendingPagePrompt struct {
	requestID uint64
	handle    cef.Handle
	popupID   int // the popup that asks, by native browser id; 0 for the tab itself
	prompt    bridge.BrowserPagePermission
	asked     time.Time
	// appLink is the address an app-link prompt opens (browserapplink.go);
	// empty for a permission CEF is holding a callback for.
	appLink  string
	profile  cef.PagePermissionProfile
	deciding bool
	intentID uint64
}

type openPopup struct {
	bridge.BrowserPopup
	opener cef.Handle
	opened time.Time
	// Native classification is independent of the opener's Go-tab lifetime.
	key        cef.BrowserKey
	context    cef.BrowserContext
	generation cef.SecureGeneration
}

// pageAccessState is the page-permission prompts and popups of this run,
// guarded by browserWiring.mu, except sessionRules (its memory-only sessionMu
// and immutable publication), operations (operationMu) and work lifetime
// (workMu). The stored decisions live in the config
// authority (settings.json), reached through config, current and subscribe.
type pageAccessState struct {
	prompts                      []pendingPagePrompt
	popups                       []openPopup
	dialogs                      []pendingJSDialog                               // page JavaScript dialogs (browserjsdialog.go)
	respond                      func(id uint64, accept bool, text string) error // nil: the native host (respondJSDialog)
	sessionRules                 map[cef.SecureGeneration]map[pageRuleKey]*sessionPageChoice
	sessionMu                    sync.Mutex // only bounded memory edits, never native/IO/waits
	sessionPolicy                atomic.Pointer[sessionPagePolicy]
	retiredPermissionGenerations map[cef.SecureGeneration]bool
	sessionRevision              uint64
	wakePolicy                   func()
	operationMu                  sync.Mutex
	projectionMu                 sync.Mutex // serializes snapshots; never acquired by native memory ports
	operations                   map[uint64]*pagePermissionOperation
	recoveries                   []pendingPagePrompt
	promptHeld                   map[uint64]string // why a secure page's request is off screen, by request id
	workMu                       sync.Mutex
	workStop                     func()
	workDone                     chan struct{}
	workReady                    chan struct{}
	workStartError               error
	workHost                     *cef.Host

	config    seam.ConfigControl
	current   func() ([]seam.PagePermissionRule, uint64)
	subscribe func(name string, fn func(config.Snapshot) error) func()
}

// canonicalPageOrigin reduces CEF's requesting origin to scheme://host[:port]
// through origin.Of, the one definition; host-less and unreadable origins are refused.
func canonicalPageOrigin(raw string) (string, bool) {
	o := origin.Of(raw)
	if !strings.Contains(o, "://") {
		return "", false
	}
	return o, true
}

// routePageAccessEvent consumes permission and popup events.
func (b *browserWiring) routePageAccessEvent(ev cef.Event) bool {
	switch ev.Kind {
	case cef.EventPagePermission:
		b.observePagePermission(ev)
	case cef.EventPagePermissionWithdrawn:
		b.withdrawPagePermission(ev)
	case cef.EventAppLink:
		b.observeAppLink(ev)
	case cef.EventJSDialog:
		b.observeJSDialog(ev)
	case cef.EventJSDialogReset:
		b.resetJSDialog(ev)
	case cef.EventPopupRequested, cef.EventPopupOpened, cef.EventPopupClosed, cef.EventPopupRefused,
		cef.EventPopupAborted, cef.EventPopupAddress, cef.EventPopupTitle:
		b.observePopup(ev)
	case cef.EventPrivatePopupOutcome:
		b.observePrivatePopupOutcome(ev)
	case cef.EventPopupTabAdopted:
		b.adoptPopupTab(ev)
	default:
		return false
	}
	return true
}

func (b *browserWiring) tabIDLocked(handle cef.Handle) string {
	if tab := b.tabs[handle]; tab != nil {
		return tab.ID
	}
	return ""
}

// popupLocked returns the open popup with this native browser id, or nil.
func (b *browserWiring) popupLocked(id int64) *openPopup {
	if id == 0 {
		return nil // requested, refused and aborted precede the popup browser
	}
	for i := range b.pageAccess.popups {
		if b.pageAccess.popups[i].ID == id {
			return &b.pageAccess.popups[i]
		}
	}
	return nil
}

func (b *browserWiring) observePopup(ev cef.Event) {
	p := ev.Popup
	args := []any{"module", string(seam.ModuleBrowser), "receipt", true, "opener_handle", ev.Handle,
		"popup_browser_id", p.BrowserID, "kind", ev.Kind.String()}
	b.mu.Lock()
	openerTab := b.tabIDLocked(ev.Handle)
	// Unknown isolation is redacted, never guessed ordinary from the opener.
	secure := p.Context != cef.ContentContext
	loggedURL := secureLogURL(secure, p.URL)
	if p.Context == cef.PrivateContext {
		loggedURL = privatePopupHost(p.URL)
	}
	args = append(args, "opener_tab_id", openerTab, "secure", p.Context == cef.SecureContext, "profile_context", p.Context,
		"native_browser_key", ev.Key.String(), "profile_generation", p.Generation.String())
	changed := false
	switch ev.Kind {
	case cef.EventPopupRequested:
		route := "page_popup"
		if p.AsTab {
			route = "tab_adopted"
		}
		args = append(args, "popup_id", p.PopupID, "user_gesture", p.UserGesture, "disposition", p.Disposition,
			"disposition_name", cef.DispositionName(p.Disposition), "no_javascript_access", p.NoJavaScriptAccess,
			"route", route, "target_url", loggedURL)
	case cef.EventPopupRefused:
		args = append(args, "target_url", loggedURL)
		if p.CaptureWithheld {
			args = append(args, "cause", securecapture.PopupRetiredCause, "effect", "popup_retired_unshown")
		} else if p.WindowError >= 0 {
			args = append(args, "cause", "popup_window_create_failed", "win32_error", p.WindowError)
		} else {
			args = append(args, "tracked_popups", p.TrackedAt, "cause", "popup_limit_reached")
		}
	case cef.EventPopupAborted:
		args = append(args, "popup_id", p.PopupID)
	case cef.EventPopupOpened:
		owner, ownerTab := ev.Handle, openerTab
		if p.Standalone {
			owner, ownerTab = 0, "" // no tab's own
		}
		b.pageAccess.popups = append(b.pageAccess.popups, openPopup{opener: owner, opened: time.Now(), key: ev.Key, context: p.Context, generation: p.Generation,
			BrowserPopup: bridge.BrowserPopup{ID: p.BrowserID, OpenerTabID: ownerTab, URL: shell.RedactNavigationURL(p.URL)}})
		args = append(args, "url", loggedURL, "url_source", p.URLSource)
		changed = true
	case cef.EventPopupAddress, cef.EventPopupTitle:
		for i := range b.pageAccess.popups {
			if b.pageAccess.popups[i].ID != p.BrowserID || b.pageAccess.popups[i].key != ev.Key {
				continue
			}
			if ev.Kind == cef.EventPopupAddress {
				b.pageAccess.popups[i].URL = shell.RedactNavigationURL(p.URL)
			} else {
				b.pageAccess.popups[i].Title = p.Title
			}
			changed = true
		}
	case cef.EventPopupClosed:
		kept := b.pageAccess.popups[:0]
		for _, pop := range b.pageAccess.popups {
			if pop.ID == p.BrowserID && pop.key == ev.Key {
				args = append(args, "recorded_opener_tab_id", pop.OpenerTabID, "open_ms", time.Since(pop.opened).Milliseconds())
				changed = true
				continue
			}
			kept = append(kept, pop)
		}
		b.pageAccess.popups = kept
	}
	b.mu.Unlock()
	level := b.log.Info
	if ev.Kind == cef.EventPopupRefused && !p.CaptureWithheld {
		level = b.log.Warn
	} else if ev.Kind == cef.EventPopupAddress || ev.Kind == cef.EventPopupTitle {
		level = b.log.Debug // page-driven and frequent; page titles are never logged
	}
	level("browser popup", args...)
	b.withdrawPopupAppLinks(ev)
	if changed && !b.browserWindowTearingDown() {
		b.postState()
	}
}

// logPopupsClosingWithOpener is the receipt for the shim closing a tab's popups.
func (b *browserWiring) logPopupsClosingWithOpener(handle cef.Handle) {
	b.mu.Lock()
	var ids []int64
	for _, pop := range b.pageAccess.popups {
		if pop.opener == handle {
			ids = append(ids, pop.ID)
		}
	}
	b.mu.Unlock()
	if len(ids) > 0 {
		b.log.Info("browser popups closing with opener", "module", string(seam.ModuleBrowser), "receipt", true,
			"opener_handle", handle, "popup_browser_ids", ids)
	}
}

// closePopupsWithTab closes the popups of a tab that stays open (the final tab
// going Home); the UI promises they close with the tab.
func (b *browserWiring) closePopupsWithTab(handle cef.Handle, tabID, reason string) {
	b.mu.Lock()
	var ids []int64
	for _, pop := range b.pageAccess.popups {
		if pop.opener == handle {
			ids = append(ids, pop.ID)
		}
	}
	host := b.adapter.host
	b.mu.Unlock()
	issued, err := host.ClosePagePopups(handle)
	if err != nil {
		b.log.Warn("browser popups closing with tab failed", "effect", "popups_may_outlive_their_tab", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tabID, "opener_handle", handle, "reason", reason, "popup_browser_ids", ids, "error", err)
		return
	}
	if issued > 0 || len(ids) > 0 {
		b.log.Info("browser popups closing with tab", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tabID, "opener_handle", handle, "reason", reason, "popup_browser_ids", ids, "closes_issued", issued)
	}
}

// pageRules is the stored permission decisions for a post or reply.
func (b *browserWiring) pageRules() []seam.PagePermissionRule {
	rules := []seam.PagePermissionRule{}
	if b.pageAccess.current != nil {
		stored, _ := b.pageAccess.current()
		rules = append(rules, stored...)
	}
	return rules
}
