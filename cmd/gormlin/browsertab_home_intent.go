package main

import (
	"strings"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// tabHomeIntent owns one prior-page snapshot on an ordinary retained child.
// It is not a native document token or proof that its navigation loaded.
type tabHomeIntent struct {
	handle                         cef.Handle
	key                            cef.BrowserKey
	tabID                          string
	snapshot                       browserTabState
	operation                      seam.OpaqueID
	issued                         bool
	promptID                       uint64
	navigation                     *retainedTabNavigation
	resolved, declined             bool
	addressSeq, pinMutation, order uint64
}

func localHomeAddress(url string) bool {
	return strings.TrimSuffix(url, "/") == strings.TrimSuffix(localBrowserHomeURL, "/")
}

func (b *browserWiring) prepareFinalHomeLocked(tab *browserTabState, snapshot browserTabState) *tabHomeIntent {
	if pending := tab.homeSettlement; pending != nil && !pending.resolved {
		return pending
	}
	if prompt := tab.homePrompt; prompt != nil && !prompt.declined && (prompt.promptID != 0 || (!prompt.snapshot.untouchedHome && tab.homeAddressSeq == prompt.addressSeq)) {
		return prompt
	}
	if tab.homeIntent != nil && (!tab.homeIntent.issued || !localHomeAddress(tab.URL)) {
		return tab.homeIntent
	}
	snapshot.homeIntent = nil
	snapshot.homeSettlement, snapshot.homePrompt = nil, nil
	snapshot.adoption, snapshot.creation = nil, nil
	snapshot.selection = nil
	snapshot.reuseIntent = nil
	b.persistence.reopenSequence++
	intent := &tabHomeIntent{handle: tab.Handle, key: tab.Key, tabID: tab.ID, snapshot: snapshot, addressSeq: tab.homeAddressSeq, order: b.persistence.reopenSequence}
	intent.navigation = b.newRetainedTabNavigationLocked(tab)
	intent.operation = intent.navigation.operation
	tab.homeIntent, tab.untouchedHome = intent, false
	tab.homeSettlement, tab.homePrompt = intent, intent
	return intent
}

func (b *browserWiring) recordFinalHomeIssued(intent *tabHomeIntent, operation seam.OpaqueID) {
	b.mu.Lock()
	changed := b.recordFinalHomeIssuedLocked(intent, operation)
	closed := len(b.closedTabs)
	b.mu.Unlock()
	if !changed {
		return
	}
	b.log.Info("browser final Home navigation retains tab", "module", string(seam.ModuleBrowser), "receipt", true,
		"tab_id", intent.tabID, "native_handle", intent.handle, "operation_id", operation,
		"navigation_outcome", "issued", "closed_snapshots", closed, "completion", "not_confirmed")
}

func (b *browserWiring) recordFinalHomeIssuedLocked(intent *tabHomeIntent, operation seam.OpaqueID) bool {
	if intent.issued || intent.declined || intent.resolved {
		return false
	}
	intent.issued, intent.operation = true, operation
	intent.resolved = true
	if !intent.snapshot.untouchedHome {
		snapshot := intent.snapshot
		snapshot.reopenSlot, snapshot.reopenSource = 1, operation
		snapshot.reopenOrder = intent.order
		b.insertClosedSnapshotLocked(snapshot)
	}
	if tab := b.tabs[intent.handle]; tab != nil && tab.Key == intent.key && tab.ID == intent.tabID {
		if tab.homeSettlement == intent {
			tab.homeSettlement = nil
		}
		if tab.homeIntent == intent && tab.navigationIntent == intent.navigation.operation {
			tab.Pinned = false
			tab.pinVersion++
			intent.pinMutation = tab.pinVersion
			tab.untouchedHome = localHomeAddress(tab.URL)
		}
		if tab.homePrompt == intent && localHomeAddress(tab.URL) {
			tab.homePrompt = nil
		}
	}
	b.observation.Revision++
	return true
}

func (b *browserWiring) cancelUnissuedFinalHome(intent *tabHomeIntent) {
	b.mu.Lock()
	intent.resolved = true
	if tab := b.tabs[intent.handle]; tab != nil && tab.Key == intent.key && tab.homeIntent == intent && !intent.issued {
		tab.homeIntent = nil
	}
	if tab := b.tabs[intent.handle]; tab != nil && tab.Key == intent.key {
		if tab.homeSettlement == intent {
			tab.homeSettlement = nil
		}
		if tab.homePrompt == intent {
			tab.homePrompt = nil
		}
	}
	b.mu.Unlock()
}

// Called under b.mu for a native address observation on this live child.
func observeFinalHomeAddressLocked(tab *browserTabState, address string) {
	tab.homeAddressSeq++
	if old := tab.homePrompt; old != nil && old.resolved && old.promptID == 0 && tab.homeAddressSeq > old.addressSeq {
		tab.homePrompt = nil
	}
	if intent := tab.homeIntent; intent != nil && intent.issued && localHomeAddress(address) {
		tab.untouchedHome = true
	} else if !localHomeAddress(address) {
		tab.untouchedHome = false
	}
}

// supersedeFinalHomeLocked ends an outstanding home intent, but only when the
// caller still holds the exact live key it admitted the navigation for. The
// caller holds b.mu. Replay bits belong to supersedeInitialTabNavigationLocked
// alone, so a stale handle cannot cancel another tab's accepted replay here.
func (b *browserWiring) supersedeFinalHomeLocked(key cef.BrowserKey) {
	if !key.Valid() {
		return
	}
	tab := b.tabs[key.Handle()]
	if tab == nil || tab.Key != key {
		return
	}
	tab.homeIntent, tab.untouchedHome = nil, false
}

func (b *browserWiring) declineFinalHome(handle cef.Handle, promptID uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	tab := b.tabs[handle]
	if tab == nil {
		return false
	}
	intent := tab.homePrompt
	if intent == nil || intent.promptID != promptID {
		intent = tab.homeSettlement
	}
	if intent == nil || intent.promptID != promptID {
		intent = tab.homeIntent
	}
	if intent == nil || intent.promptID != promptID {
		return false
	}
	intent.resolved, intent.declined = true, true
	for i := range b.closedTabs {
		if intent.operation != "" && b.closedTabs[i].reopenSource == intent.operation {
			b.closedTabs = append(b.closedTabs[:i], b.closedTabs[i+1:]...)
			break
		}
	}
	if tab.homeIntent == intent {
		tab.homeIntent, tab.untouchedHome = nil, false
	}
	if tab.homeSettlement == intent {
		tab.homeSettlement = nil
	}
	if tab.homePrompt == intent {
		tab.homePrompt = nil
	}
	if intent.pinMutation != 0 && tab.pinVersion == intent.pinMutation {
		tab.Pinned = intent.snapshot.Pinned
		tab.pinVersion++
	}
	b.observation.Revision++
	return true
}
