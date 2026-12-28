package main

import (
	"net/url"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A saved layout restores every tab, but only one of them is the tab the
// operator is looking at: the rest are created hidden. Loading their pages at
// startup spends the window's first paint on tabs nobody is watching, so an
// ordinary hidden tab keeps its address, title and basis on the tab row
// (deferredTabNavigation, R1) and stays on about:blank until it is selected (R3).

// savedActiveID is the saved tab the restore selects: id when it names a saved
// tab, otherwise the first row, and "" when nothing was saved. A layout whose
// active tab has since closed is read as its first row.
func savedActiveID(tabs []seam.BrowserTab, id string) string {
	if id != "" {
		for _, tab := range tabs {
			if tab.ID == id {
				return id
			}
		}
	}
	if len(tabs) == 0 {
		return ""
	}
	return tabs[0].ID
}

// deferSavedTab retains saved's page on tab instead of loading it now, and
// reports whether it did. Only an ordinary tab that is not the selected one and
// has an absolute HTTP(S) address with a host can wait: a secure or private
// page, and anything that is not a web address, restores exactly as before, and
// the row is left untouched then. ticket stays nil until activation dispatches.
func deferSavedTab(tab *browserTabState, saved seam.BrowserTab, activeID string) bool {
	if tab == nil || saved.ID == "" || activeID == "" || saved.ID == activeID {
		return false
	}
	if tab.Secure || tab.Private || saved.Secure || saved.Private {
		return false
	}
	address, err := url.Parse(saved.URL)
	if err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") {
		return false
	}
	tab.deferred = &deferredTabNavigation{key: tab.Key, url: saved.URL, title: saved.Title, basis: saved.RestoreBasis}
	tab.URL, tab.Title, tab.Loading = "about:blank", "New tab", false
	return true
}
