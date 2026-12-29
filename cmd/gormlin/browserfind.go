package main

import (
	"context"
	"errors"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// tabFind is one tab's search in the find bar. search numbers what Chromium was
// asked last; an answer to anything before that is dropped.
type tabFind struct {
	bridge.BrowserFind
	search int
}

// findInPage searches the active tab. next true goes to a match: the first one
// of a new text, the next or previous one of the same text. next false only
// counts and marks them (the bar was opened with the last text in it). An empty
// query clears the search. The query text is not logged.
func (b *browserWiring) findInPage(ctx context.Context, query string, forward, next bool) error {
	b.mu.Lock()
	handle, tab := b.activeHandle, b.activeTabLocked()
	if tab == nil || b.adapter == nil {
		b.mu.Unlock()
		return errors.New("no active browser tab to search")
	}
	if query == "" {
		tab.find = nil
	} else if tab.find == nil || tab.find.Query != query {
		tab.find = &tabFind{BrowserFind: bridge.BrowserFind{Query: query}}
	}
	b.chrome.findSearch++
	search := b.chrome.findSearch
	if tab.find != nil {
		tab.find.search = search
	}
	b.mu.Unlock()
	if err := b.adapter.host.Find(ctx, handle, search, query, forward, next); err != nil {
		b.log.Warn("browser find failed", "effect", "find_in_page_not_performed", "module", string(seam.ModuleBrowser), "handle", handle,
			"forward", forward, "next", next, "error", err)
		return err
	}
	b.log.Debug("browser find issued", "module", string(seam.ModuleBrowser), "handle", handle,
		"search", search, "forward", forward, "next", next, "query_len", len(query))
	b.postState()
	return nil
}

// stopFind ends the active tab's search as the find bar closes, and gives the
// keyboard back to the page.
func (b *browserWiring) stopFind(ctx context.Context) error {
	b.mu.Lock()
	handle, tabID, visible := b.activeHandle, b.activeTabID, b.stageVisible
	b.mu.Unlock()
	if handle == 0 || b.adapter == nil {
		return nil
	}
	if err := b.endFind(ctx, handle, "bar_closed"); err != nil {
		return err
	}
	b.postState()
	return b.focusNativeTab(ctx, b.adapter.host, handle, tabID, "find_closed", visible)
}

// endFind ends the search of one tab, if it has one.
func (b *browserWiring) endFind(ctx context.Context, handle cef.Handle, cause string) error {
	b.mu.Lock()
	tab := b.tabs[handle]
	had := tab != nil && tab.find != nil
	if had {
		tab.find = nil
	}
	b.mu.Unlock()
	if !had || b.adapter == nil {
		return nil
	}
	if err := b.adapter.host.StopFinding(ctx, handle); err != nil {
		b.log.Warn("browser find stop failed", "effect", "find_highlights_may_remain", "module", string(seam.ModuleBrowser), "handle", handle, "cause", cause, "error", err)
		return err
	}
	b.log.Debug("browser find stopped", "module", string(seam.ModuleBrowser), "handle", handle, "cause", cause)
	return nil
}

// endFindOnNewDocument ends a search when its tab shows another document.
// Chromium would otherwise take the same text for the old search and find
// nothing on the new page.
func (b *browserWiring) endFindOnNewDocument(handle cef.Handle) {
	ctx, cancel := context.WithTimeout(context.Background(), keyboardActionTimeout)
	defer cancel()
	_ = b.endFind(ctx, handle, "new_document") // endFind logged it
}

// observeFindResult records CEF's match count for a tab's search.
func (b *browserWiring) observeFindResult(ev cef.Event) {
	count, active, done := ev.Find.Count, ev.Find.ActiveOrdinal, ev.Find.Final
	b.log.Debug("browser find result", "module", string(seam.ModuleBrowser), "handle", ev.Handle,
		"search", ev.Find.Search, "count", count, "active", active, "final", done)
	if !done && active == 0 {
		return // a count on its way, before the match is chosen: it would flash "0 of 1" at every letter
	}
	b.mu.Lock()
	tab := b.tabs[ev.Handle]
	if tab == nil || tab.find == nil || ev.Find.Search != tab.find.search {
		b.mu.Unlock()
		return
	}
	tab.find.Count, tab.find.Active, tab.find.Done = count, active, done
	b.mu.Unlock()
	b.postState()
}
