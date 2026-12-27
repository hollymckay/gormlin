package main

import (
	"context"
	"fmt"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
	"time"
)

func (b *browserWiring) loadStartupLibrary(ctx context.Context) error {
	state := &b.startupState
	state.historyLoadStarted = time.Now()
	if b.libraryStore != nil {
		if err := b.libraryStore.MigrateLegacyHistory(ctx); err != nil {
			return &browserStartFailure{reason: historyWipeFailed, err: fmt.Errorf("clear legacy browser history: %w", err)}
		}
		loaded, loadErr := b.libraryStore.Load(ctx)
		if loadErr != nil {
			return b.startFailed("The Browser did not start: its saved tabs or bookmarks could not be read.",
				fmt.Errorf("browser wiring: load browser library: %w", loadErr))
		}
		state.saved = loaded
		// A page shorter than the database is the library's declared list
		// (palace_link.go pageSize): the store keeps every entry and the browser
		// lists the newest page, which the history panel says out loud
		// (frontend/src/browser/browserHistoryState.ts). The store's own INFO
		// receipt carries page_size and total, so a boot WARN here would repeat a
		// permanent state nobody can act on.
	} else {
		state.saved.HistoryReadError = fmt.Errorf("browser history store unavailable")
	}

	return nil
}

func (b *browserWiring) attachStartupBrowser(lifetime context.Context) error {
	host, handle, attached := b.sh.BrowserChild()
	if !attached {
		err := &ErrBrowserEngineMissing{Code: ErrCodeBrowserEngineMissing,
			Reason: "CEF Views Browser surface is unavailable after shell startup"}
		b.mu.Lock()
		b.reason = err.Error()
		b.mu.Unlock()
		b.log.Error("browser wiring missing CEF view", "effect", "browser_unavailable", "module", string(seam.ModuleBrowser),
			"receipt", true, "stage", "browser-wiring", "error", err)
		b.postState()
		return fmt.Errorf("browser wiring: %w", err)
	}

	key, valid := host.BrowserKey(handle)
	if !valid {
		return fmt.Errorf("browser wiring: initial browser identity is unavailable")
	}
	state := &b.startupState
	state.host, state.handle, state.key = host, handle, key
	// One saved tab is the selected one, also when the layout's ActiveID has
	// since closed: the restore and the restart snapshot both read this field.
	state.saved.ActiveID = savedActiveID(state.saved.Tabs, state.saved.ActiveID)
	saved := state.saved
	b.publishStartupRestart(host, saved)
	b.adapter = &cefBrowserHost{
		host:             host,
		handle:           handle,
		events:           make(chan browsertools.HostEvent, 128),
		activeHandle:     func() cef.Handle { b.mu.Lock(); defer b.mu.Unlock(); return b.activeHandle },
		guard:            b.guardHandleRead,
		beginPrivateRead: b.beginPrivateRead,
	}
	initial := seam.BrowserTab{ID: string(seam.NewOpaqueID()), URL: "about:blank", Title: "New tab"}
	if len(saved.Tabs) > 0 {
		initial = saved.Tabs[0]
	}
	b.mu.Lock()
	b.targetID = string(seam.NewOpaqueID())
	b.generation++
	for _, oldTab := range b.tabs {
		b.cancelFaviconReadLocked(oldTab)
		oldTab.FaviconURL = cef.ReplaceFaviconAsset(oldTab.FaviconURL, nil)
	}
	b.tabs = map[cef.Handle]*browserTabState{}
	b.tabOrder = []cef.Handle{handle}
	b.activeHandle = handle
	b.activeTabID = initial.ID
	initialTab := &browserTabState{ID: initial.ID, Handle: handle, Key: key, URL: initial.URL, Title: initial.Title, Loading: initial.Loading, Pinned: initial.Pinned}
	b.tabs[handle] = initialTab
	// The page is observed through the row, since a saved tab that is not the
	// selected one is left blank here and loads when it is selected.
	state.initialDeferred = deferSavedTab(initialTab, initial, saved.ActiveID)
	b.url, b.title, b.loading = initialTab.URL, initialTab.Title, initialTab.Loading
	b.history, b.bookmarks, b.closedTabs = saved.History, saved.Bookmarks, closedTabStates(saved.Closed)
	b.historyStatus = initialHistoryStatus(saved, b.libraryStore != nil)
	b.answers = append([]seam.BrowserAnswerReference(nil), saved.Answers...)
	b.closedAnswers = make(map[string]struct{}, len(saved.ClosedAnswers))
	for _, id := range saved.ClosedAnswers {
		b.closedAnswers[id] = struct{}{}
	}
	b.mu.Unlock()
	b.retainStartupTab(initial.ID, key, state.initialDeferred)
	b.logHistoryOutcome("initial_load", state.historyLoadStarted, saved.HistoryReadError)
	if err := host.RequestStageRemeasure(); err != nil {
		b.log.Warn("browser initial geometry remeasure unavailable", "effect", "page_view_size_set_on_next_remeasure", "module", "browser", "cause", err)
	}
	host.SetPrivatePopupPolicy(b.privatePopupsBlocked)
	host.SetPrivateExtensionWindowOutcome(b.postPrivateExtensionWindowOutcome)
	host.SetExtensionWindowOpen(func(ctx context.Context, url string, private bool) (cef.ExtensionWindowReplacement, error) {
		return b.openExtensionWindow(ctx, host, url, private)
	})

	return nil
}
