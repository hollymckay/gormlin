package main

import (
	"strings"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/neterr"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The strip under the address bar reports the failure the committed document
// stands for. CEF calls OnLoadError without OnLoadStart for a failed
// navigation whose error page commits, and again with ERR_ABORTED for a
// provisional load that never commits (Stop, a replacing navigation, Chrome's
// suppressed auto-reload of an error page). That abort changes nothing the
// strip reports; a new commit (EventLoadStart) or address clears a failure.

// loadErrorReport is one main-frame load error and what the tab now reports.
type loadErrorReport struct {
	tabID, decision string
	code, reported  int64
	failedURL       string
}

func (b *browserWiring) applyLoadErrorLocked(tab *browserTabState, ev cef.Event) loadErrorReport {
	code, failedURL := ev.LoadError.Code, ev.LoadError.URL
	r := loadErrorReport{tabID: tab.ID, code: code, failedURL: failedURL}
	// A page's link to another application is cancelled before it loads
	// (cef.IsAppLink); the page it came from stands and has not failed.
	if code == netErrAborted && cef.IsAppLink(failedURL) {
		r.decision, r.reported = "app_link_page_kept", tab.loadErrorCode
		return r
	}
	// The error page stands at the failed address, as in Chrome, so a tab
	// restored to an unreachable site is not saved as about:blank. A
	// cancelled navigation (ERR_ABORTED) leaves the committed page.
	if code != netErrAborted && failedURL != "" {
		tab.URL = failedURL
		if ev.Handle == b.activeHandle {
			b.url = failedURL
		}
	}
	// A cancelled load (Stop, a replacing navigation) leaves the committed
	// page or the committed failure as it was: it is not shown, because a
	// line that comes and goes under the address bar resizes the page.
	if code == netErrAborted {
		r.decision, r.reported = "aborted_load_not_shown", tab.loadErrorCode
		return r
	}
	tab.LoadError, tab.loadErrorCode = boundedBrowserCause(failedURL, code), code
	r.decision, r.reported = "reported", code
	return r
}

func (b *browserWiring) logLoadError(ev cef.Event, r loadErrorReport) {
	b.log.Info("browser load error observed", "module", string(seam.ModuleBrowser),
		"handle", ev.Handle, "tab_id", r.tabID, "active", ev.Handle == b.activeHandle,
		"net_error", neterr.Text(int(r.code)), "target_url", tabLogURL(b.tabPrivate(ev.Handle), b.tabSecure(ev.Handle), r.failedURL),
		"decision", r.decision, "reported_net_error", neterr.Text(int(r.reported)))
}

func boundedBrowserCause(failedURL string, code int64) string {
	value := "load failed: " + neterr.Text(int(code))
	if failedURL != "" {
		value += " for " + failedURL
	}
	value = strings.TrimSpace(value)
	if len(value) > 256 {
		value = value[:256]
	}
	return value
}

// showingErrorPage reports whether the tab's committed document is Chromium's
// error page for a reported failure. An aborted load over a real page leaves
// that page committed, so its titles are still the page's own.
func (t *browserTabState) showingErrorPage() bool {
	return t.loadErrorCode != 0 && t.loadErrorCode != netErrAborted
}

// titleKept names a history entry whose title an error page did not replace.
type titleKept struct {
	tabID, entryID, url string
	code                int64
}

// observeTitleLocked applies a title callback. The tab shows the title it
// has, error page or not, but an error page's title (the host name) is not
// the page's: the history entry keeps the title of the page it was saved
// for. The returned entry id is empty when the history title was applied.
func (b *browserWiring) observeTitleLocked(tab *browserTabState, ev cef.Event) titleKept {
	tab.Title = ev.Title
	tab.titlePending = false
	if ev.Handle == b.activeHandle {
		b.title = ev.Title
	}
	if tab.showingErrorPage() {
		return titleKept{tabID: tab.ID, entryID: tab.historyEntryID, url: tab.URL, code: tab.loadErrorCode}
	}
	b.updateHistoryTitleLocked(tab, ev.Title)
	return titleKept{}
}

func (b *browserWiring) logHistoryTitleKept(k titleKept) {
	if k.entryID == "" {
		return
	}
	b.log.Info("browser history title kept: error page title ignored", "module", string(seam.ModuleBrowser),
		"tab_id", k.tabID, "entry_id", k.entryID, "net_error", neterr.Text(int(k.code)),
		"target_url", secureLogURL(b.tabSecureByID(k.tabID), k.url))
}
