package main

import (
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func deferTestTabs(ids ...string) []seam.BrowserTab {
	tabs := make([]seam.BrowserTab, 0, len(ids))
	for _, id := range ids {
		tabs = append(tabs, seam.BrowserTab{ID: id, URL: "https://example.com/" + id, Title: id})
	}
	return tabs
}

// A layout whose selected tab has since closed restores its first row, and an
// empty layout has nothing to select.
func TestSavedActiveID(t *testing.T) {
	cases := []struct {
		name string
		tabs []seam.BrowserTab
		id   string
		want string
	}{
		{"selected row is saved", deferTestTabs("a", "b"), "b", "b"},
		{"first saved row selected", deferTestTabs("a", "b"), "a", "a"},
		{"closed selection falls back to the first", deferTestTabs("a", "b"), "gone", "a"},
		{"no selection falls back to the first", deferTestTabs("a", "b"), "", "a"},
		{"nothing saved", nil, "gone", ""},
	}
	for _, c := range cases {
		if got := savedActiveID(c.tabs, c.id); got != c.want {
			t.Errorf("%s: savedActiveID = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDeferSavedTab(t *testing.T) {
	web := seam.BrowserTab{ID: "saved", URL: "https://example.com/page", Title: "Example", RestoreBasis: "layout"}
	cases := []struct {
		name     string
		tab      browserTabState
		saved    seam.BrowserTab
		activeID string
		want     bool
	}{
		{name: "first saved row is not the selected one", tab: browserTabState{ID: web.ID}, saved: web, activeID: "other", want: true},
		{name: "later saved row is not the selected one", tab: browserTabState{ID: web.ID}, saved: web, activeID: "first", want: true},
		{name: "selected saved row loads now", tab: browserTabState{ID: web.ID}, saved: web, activeID: web.ID},
		{name: "no saved selection", tab: browserTabState{ID: web.ID}, saved: web},
		{name: "saved row without an id", tab: browserTabState{}, saved: seam.BrowserTab{URL: web.URL}, activeID: "first"},
		{name: "empty address", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID}, activeID: "first"},
		{name: "secure saved row", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: web.URL, Title: web.Title, Secure: true}, activeID: "first"},
		{name: "private saved row", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: web.URL, Title: web.Title, Private: true}, activeID: "first"},
		{name: "secure live row", tab: browserTabState{ID: web.ID, Secure: true}, saved: web, activeID: "first"},
		{name: "private live row", tab: browserTabState{ID: web.ID, Private: true}, saved: web, activeID: "first"},
		{name: "not a web address", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: "file:///C:/notes.html"}, activeID: "first"},
		{name: "no host", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: "https://"}, activeID: "first"},
		{name: "not absolute", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: "/local/page"}, activeID: "first"},
		{name: "unparsable", tab: browserTabState{ID: web.ID}, saved: seam.BrowserTab{ID: web.ID, URL: "http://[::1"}, activeID: "first"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			tab, before := c.tab, c.tab
			if got := deferSavedTab(&tab, c.saved, c.activeID); got != c.want {
				t.Fatalf("deferSavedTab = %t, want %t", got, c.want)
			}
			if !c.want {
				if tab.deferred != nil {
					t.Fatal("an ineligible saved tab retained a page to load later")
				}
				if tab.URL != before.URL || tab.Title != before.Title || tab.Loading != before.Loading {
					t.Fatalf("ineligible row changed: (%q, %q, %t)", tab.URL, tab.Title, tab.Loading)
				}
				return
			}
			if tab.deferred == nil {
				t.Fatal("eligible saved tab has no retained page")
			}
			// Observed is the blank shell row; intent is what was saved for it.
			if tab.URL != "about:blank" || tab.Title != "New tab" || tab.Loading {
				t.Fatalf("retained row is not blank: (%q, %q, %t)", tab.URL, tab.Title, tab.Loading)
			}
			if tab.URL == c.saved.URL {
				t.Fatalf("retained row published the saved address %q as loaded", c.saved.URL)
			}
			if tab.deferred.url != c.saved.URL || tab.deferred.title != c.saved.Title || tab.deferred.basis != c.saved.RestoreBasis {
				t.Fatalf("retained intent = (%q, %q, %q), want (%q, %q, %q)",
					tab.deferred.url, tab.deferred.title, tab.deferred.basis,
					c.saved.URL, c.saved.Title, c.saved.RestoreBasis)
			}
			if tab.deferred.key != tab.Key {
				t.Fatal("retained page is not bound to this exact browser")
			}
			if tab.deferred.ticket != nil {
				t.Fatal("registration dispatched the retained page")
			}
			if tab.ID != before.ID || tab.Handle != before.Handle || tab.Pinned != before.Pinned {
				t.Fatal("retaining the page changed the row identity or its pins")
			}
		})
	}
}
