package main

import (
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The saved layout names an active tab that is not always one of the saved
// rows: a secure or private active tab is never saved, and an active tab can
// close between save and load. Restore still has to point at a real row, so
// the first saved row stands in.
func TestSavedActiveIDFallsBackToFirstRow(t *testing.T) {
	tabs := []seam.BrowserTab{{ID: "tab-1"}, {ID: "tab-2"}}
	if got := savedActiveID(tabs, "tab-2"); got != "tab-2" {
		t.Fatalf("saved active row present: %q, want tab-2", got)
	}
	if got := savedActiveID(tabs, "tab-9"); got != "tab-1" {
		t.Fatalf("saved active row inactive (not in the layout): %q, want the first row tab-1", got)
	}
	if got := savedActiveID(tabs, ""); got != "tab-1" {
		t.Fatalf("no saved active id: %q, want the first row tab-1", got)
	}
	if got := savedActiveID(nil, "tab-2"); got != "" {
		t.Fatalf("no saved rows: %q, want empty", got)
	}
	if got := savedActiveID(nil, ""); got != "" {
		t.Fatalf("no saved rows and no active id: %q, want empty", got)
	}
}

// The row that stands in for an inactive active tab is by that fact the
// active row and must not be deferred; the rest of the layout still may be.
func TestFallbackActiveRowIsNotDeferred(t *testing.T) {
	tabs := []seam.BrowserTab{
		{ID: "tab-1", URL: "https://example.com/a", Title: "A"},
		{ID: "tab-2", URL: "https://example.com/b", Title: "B"},
	}
	active := savedActiveID(tabs, "tab-9")
	first := &browserTabState{ID: "tab-1", Handle: 1, URL: "about:blank", Title: "New tab"}
	if deferSavedTab(first, tabs[0], active) {
		t.Fatalf("first row %q was deferred although it is the fallback active row %q", tabs[0].ID, active)
	}
	if first.deferred != nil {
		t.Fatalf("refused row kept a deferred navigation: %+v", first.deferred)
	}
	second := &browserTabState{ID: "tab-2", Handle: 2, URL: "about:blank", Title: "New tab"}
	if !deferSavedTab(second, tabs[1], active) {
		t.Fatalf("inactive row %q was not deferred", tabs[1].ID)
	}
	if second.deferred == nil || second.deferred.url != tabs[1].URL {
		t.Fatalf("inactive row deferred %+v, want url %q", second.deferred, tabs[1].URL)
	}
}

// An ordinary inactive saved tab starts on a blank page while the saved
// address, title and basis are kept for the activation that follows. What the
// page observes (about:blank / "New tab") is never the saved intent.
func TestDeferSavedTabKeepsIntentWhileShowingBlank(t *testing.T) {
	saved := seam.BrowserTab{ID: "tab-2", URL: "https://example.com/report?q=1", Title: "Quarterly report", RestoreBasis: "layout"}
	tab := &browserTabState{ID: "tab-2", Handle: 2, URL: "about:blank", Title: "New tab"}
	if !deferSavedTab(tab, saved, "tab-1") {
		t.Fatalf("ordinary inactive saved tab %q was not deferred", saved.ID)
	}
	d := tab.deferred
	if d == nil {
		t.Fatalf("deferred navigation was not retained")
	}
	if d.key != tab.Key || d.url != saved.URL || d.title != saved.Title || d.basis != saved.RestoreBasis || d.ticket != nil {
		t.Fatalf("deferred %+v, want saved intent key %v url %q title %q basis %q and no ticket",
			d, tab.Key, saved.URL, saved.Title, saved.RestoreBasis)
	}
	if tab.URL != "about:blank" || tab.Title != "New tab" || tab.Loading {
		t.Fatalf("observed row %q %q loading %v, want the blank new tab", tab.URL, tab.Title, tab.Loading)
	}
	if d.url == tab.URL || d.title == tab.Title {
		t.Fatalf("observed row shows the saved intent: deferred %q/%q, observed %q/%q", d.url, d.title, tab.URL, tab.Title)
	}
}

func TestDeferSavedTabRefusesIneligibleRows(t *testing.T) {
	web := seam.BrowserTab{ID: "tab-2", URL: "https://example.com/report", Title: "Report", RestoreBasis: "layout"}
	withURL := func(u string) seam.BrowserTab {
		saved := web
		saved.URL = u
		return saved
	}
	withSaved := func(mutate func(*seam.BrowserTab)) seam.BrowserTab {
		saved := web
		mutate(&saved)
		return saved
	}
	cases := []struct {
		name   string
		saved  seam.BrowserTab
		active string
		mutate func(*browserTabState)
	}{
		{name: "active row", saved: web, active: "tab-2"},
		{name: "saved row has no id", saved: withSaved(func(s *seam.BrowserTab) { s.ID = "" }), active: "tab-1"},
		{name: "no active id", saved: web, active: ""},
		{name: "secure saved row", saved: withSaved(func(s *seam.BrowserTab) { s.Secure = true }), active: "tab-1"},
		{name: "private saved row", saved: withSaved(func(s *seam.BrowserTab) { s.Private = true }), active: "tab-1"},
		{name: "secure tab", saved: web, active: "tab-1", mutate: func(tab *browserTabState) { tab.Secure = true }},
		{name: "private tab", saved: web, active: "tab-1", mutate: func(tab *browserTabState) { tab.Private = true }},
		{name: "about blank", saved: withURL("about:blank"), active: "tab-1"},
		{name: "file url", saved: withURL("file:///C:/notes.html"), active: "tab-1"},
		{name: "chrome url", saved: withURL("chrome://settings"), active: "tab-1"},
		{name: "javascript url", saved: withURL("javascript:void(0)"), active: "tab-1"},
		{name: "empty url", saved: withURL(""), active: "tab-1"},
		{name: "url without host", saved: withURL("example.com/report"), active: "tab-1"},
		{name: "root relative url", saved: withURL("/report"), active: "tab-1"},
		{name: "ftp url", saved: withURL("ftp://example.com/report"), active: "tab-1"},
	}
	for _, c := range cases {
		tab := &browserTabState{ID: "tab-2", Handle: 2, URL: "about:blank", Title: "New tab"}
		if c.mutate != nil {
			c.mutate(tab)
		}
		if deferSavedTab(tab, c.saved, c.active) {
			t.Fatalf("%s: deferred an ineligible row", c.name)
		}
		if tab.deferred != nil || tab.URL != "about:blank" || tab.Title != "New tab" || tab.Loading {
			t.Fatalf("%s: refused row changed: deferred %+v url %q title %q loading %v", c.name, tab.deferred, tab.URL, tab.Title, tab.Loading)
		}
	}
}
