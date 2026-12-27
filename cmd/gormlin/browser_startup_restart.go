package main

import (
	"sync"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type browserStartupRestartTab struct {
	key      cef.BrowserKey
	accepted bool
	// deferred: registration left the saved page for its selection, so the live
	// row, not the saved address, is what the shell lists for it.
	deferred bool
}
type browserStartupRestartState struct {
	mu                  sync.Mutex
	published, complete bool
	host                *cef.Host
	saved               []seam.BrowserTab
	activeID            string
	tabs                map[string]browserStartupRestartTab
}

func (b *browserWiring) publishStartupRestart(host *cef.Host, saved library.Snapshot) {
	s := &b.startupRestart
	s.mu.Lock()
	defer s.mu.Unlock()
	s.published = true
	s.host = host
	s.saved = append([]seam.BrowserTab(nil), saved.Tabs...)
	s.activeID = saved.ActiveID
	s.tabs = make(map[string]browserStartupRestartTab)
}

// retainStartupTab records the browser a saved tab registered as, and whether
// its page waits for its selection. It never invents an accepted navigation.
func (b *browserWiring) retainStartupTab(id string, key cef.BrowserKey, deferred bool) {
	s := &b.startupRestart
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.published || s.complete {
		return
	}
	prior := s.tabs[id]
	if prior.key != key {
		prior = browserStartupRestartTab{key: key}
	}
	prior.deferred = deferred
	s.tabs[id] = prior
}
func (b *browserWiring) acceptStartupNavigation(id string, key cef.BrowserKey) {
	s := &b.startupRestart
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.published || s.complete {
		return
	}
	prior := s.tabs[id]
	if prior.key == key {
		prior.accepted = true
		s.tabs[id] = prior
	}
}
func (b *browserWiring) finishStartupRestart() {
	s := &b.startupRestart
	s.mu.Lock()
	s.complete = true
	s.mu.Unlock()
}

// This observes only short published state. It never waits on the startup
// stage mutex, native dispatch, or callbacks that fanout must keep servicing.
// keys is the caller's captured tab identity, and it keeps a deferred row's
// live replacement honest after its restore intent was superseded.
func (b *browserWiring) startupRestartSnapshot(current library.Snapshot, keys map[string]cef.BrowserKey) (library.Snapshot, bool) {
	s := &b.startupRestart
	s.mu.Lock()
	if !s.published || s.complete {
		s.mu.Unlock()
		return current, false
	}
	saved := append([]seam.BrowserTab(nil), s.saved...)
	active, host := s.activeID, s.host
	rows := make(map[string]browserStartupRestartTab, len(s.tabs))
	for id, row := range s.tabs {
		rows[id] = row
	}
	s.mu.Unlock()
	live := make(map[string]seam.BrowserTab, len(current.Tabs))
	for _, tab := range current.Tabs {
		live[tab.ID] = tab
	}
	used := make(map[string]bool, len(saved))
	tabs := make([]seam.BrowserTab, 0, len(saved)+len(current.Tabs))
	for _, tab := range saved {
		used[tab.ID] = true
		row := rows[tab.ID]
		if row.key.Valid() && host.BrowserClosed(row.key) {
			continue
		}
		if now, ok := live[tab.ID]; ok && (row.accepted || (row.deferred && row.key.Valid() && keys[tab.ID] == row.key)) {
			tab = now
		}
		tabs = append(tabs, tab)
	}
	for _, tab := range current.Tabs {
		if !used[tab.ID] {
			tabs = append(tabs, tab)
		}
	}
	current.Tabs = tabs
	exists := func(id string) bool {
		for _, tab := range tabs {
			if tab.ID == id {
				return true
			}
		}
		return false
	}
	if exists(active) {
		current.ActiveID = active
	} else if !exists(current.ActiveID) {
		current.ActiveID = ""
		if len(tabs) > 0 {
			current.ActiveID = tabs[0].ID
		}
	}
	return current, true
}
