package main

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const localBrowserHomeURL = "gormlin://home/"

func (b *browserWiring) populateLibraryLocked(result *bridge.BrowserControlResult) {
	result.BlockPopupsInPrivateTabs = b.privatePopupsBlocked != nil && b.privatePopupsBlocked()
	result.Tabs = b.tabSnapshotsLocked()
	result.ActiveTabID = b.activeTabID
	result.HistoryStatus = b.historyStatus
	result.History = append([]seam.BrowserHistoryEntry(nil), b.history...)
	result.Bookmarks = append([]seam.BrowserBookmark(nil), b.bookmarks...)
	result.Answers = append([]seam.BrowserAnswerReference(nil), b.answers...)
	b.populateChromeLocked(result)
	result.Secure = b.publishedSecureStatusLocked()
	result.URL, result.Title = b.publishedPageLocked()
	result.Navigation = b.publishedNavigationLocked(result.Navigation)
}
func (b *browserWiring) switchTab(ctx context.Context, tabID string) error {
	ctx = b.ordinaryEffectContext(ctx)
	scope, _ := ctx.Value(browserSelectionScopeKey{}).(browserSelectionScope)
	b.mu.Lock()
	if scope.id == 0 {
		if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
			b.mu.Unlock()
			return err
		}
	}
	target := b.tabByIDLocked(tabID)
	if target == nil || b.adapter == nil {
		b.mu.Unlock()
		return fmt.Errorf("browser tab not found")
	}
	// An agent switch prepared against one tab must still find that exact tab,
	// including when it committed or was replaced since, before any shortcut.
	if err := b.checkDeferredSwitchLocked(ctx, target); err != nil {
		b.mu.Unlock()
		return err
	}
	if err := b.secureHiddenLocked(target.Handle, target.Key); err != nil {
		b.mu.Unlock()
		return err
	}
	old := b.activeHandle
	// The agent's switch_tab stamps its exact prepared tab in ctx. A state this
	// switch creates for that stamp carries the agent's claim and nothing else:
	// a state kept from another owner (a popup adoption's) keeps its own claim,
	// and no operation inherits an earlier one's.
	_, agentClaim := ctx.Value(browserDeferredSwitchKey{}).(browserDeferredSwitchStamp)
	// Already attached is settled unless the tab still holds its saved page
	// unloaded; a prompt selection never loads it.
	if old == target.Handle && b.attached && (target.deferred == nil || scope.id != 0) {
		b.mu.Unlock()
		return nil
	}
	// Past the shortcut, an ordinary reselection of the tab already active (or an
	// agent's stamped switch to it) must not reuse an agent's earlier claim: that
	// selection is replaced by a fresh owner for this call, even once the saved
	// page has committed. A prompt-owned selection is never displaced.
	prior := target.selection
	takeover := old == target.Handle && scope.id == 0 && (prior == nil || prior.promptScope == 0) &&
		(agentClaim || (prior != nil && prior.agentClaim))
	// Replacing the active tab's own pending selection (X->Y->Y) must not drop the
	// hide it still owes: the tab it hid can stay visible until that hide lands.
	// Only the debt crosses, under b.mu; the prior owner keeps its own tickets,
	// and its activation is never read here.
	var owedKey cef.BrowserKey
	var owedID string
	if prior != nil && old == target.Handle {
		owedKey, owedID = prior.hideKey, prior.hideID
	}
	state := target.selection
	inherited := false
	// An ordinary selection of a tab holding its saved page always claims it
	// with a fresh owner: the load's ticket belongs to the tab's saved page,
	// not to a selection state, and a quick reselection takes it over. A
	// superseded agent claim is replaced the same way, carrying only the hide.
	if takeover || (target.deferred != nil && scope.id == 0) {
		state = &browserTabRestoreState{host: b.adapter.host, activeID: target.ID, promptScope: scope.id, nativeGuard: scope.guard,
			agentClaim: agentClaim, hideKey: owedKey, hideID: owedID}
		target.selection = state
		inherited = owedKey.Valid() || owedID != ""
	} else if old != target.Handle || state == nil || state.promptScope != scope.id {
		if old == target.Handle && target.adoption != nil && scope.id == 0 {
			state = &target.adoption.activation
		} else {
			state = &browserTabRestoreState{host: b.adapter.host, activeID: target.ID, promptScope: scope.id, nativeGuard: scope.guard,
				agentClaim: agentClaim, hideKey: owedKey, hideID: owedID}
			inherited = owedKey.Valid() || owedID != ""
		}
		target.selection = state
	}
	b.mu.Unlock()
	if inherited {
		b.log.Info("browser tab switch carried an unresolved hide", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tabID, "hide_key", owedKey.String(), "hide_tab_id", owedID, "agent_claim", agentClaim)
	}
	err := b.restoreSavedActivation(ctx, state)
	b.postState()
	if err != nil {
		return err
	}
	b.mu.Lock()
	current, visible, host, handle := b.activeTabID == tabID && b.attached, b.stageVisible, b.adapter.host, b.activeHandle
	searching := current && b.findCopyLocked() != nil
	b.mu.Unlock()
	if searching {
		_ = b.focusShellForField(ctx, "open_find", tabID) // its find bar shows again and takes the keyboard; a failure is logged there
	} else if current {
		_ = b.focusNativeTab(ctx, host, handle, tabID, "human_tab_activation", visible)
	}
	b.saveLibrary()
	return nil
}
func (b *browserWiring) closeTab(ctx context.Context, tabID string) (*seam.BrowserNavigationReceipt, error) {
	ctx = b.ordinaryEffectContext(ctx)
	b.presentationMu.Lock()
	b.mu.Lock()
	if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
		b.mu.Unlock()
		b.presentationMu.Unlock()
		return nil, err
	}
	var target *browserTabState
	for _, tab := range b.tabs {
		if tab.ID == tabID {
			target = tab
			break
		}
	}
	if target == nil {
		b.mu.Unlock()
		b.presentationMu.Unlock()
		return nil, fmt.Errorf("browser tab not found")
	}
	if len(b.tabs) == 1 && !target.Secure && !target.Private {
		binding, bound := browserTargetFromContext(ctx)
		if !bound || binding.handle != target.Handle || binding.targetID != b.targetID || binding.generation != b.generation {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			return nil, fmt.Errorf("browser target changed before final-tab Home navigation")
		}
		snapshot := freezeCloseReplayLocked(target)
		// The tab stays (it navigates Home); its prior page enters the
		// recently closed list with this close's cause. The snapshot is frozen
		// now, so a saved page this tab never loaded is carried by the closed
		// row, not by the tab that stays open.
		snapshot.closeCause = operationCause(ctx, "operator_close")
		intent := b.prepareFinalHomeLocked(target, snapshot)
		n := intent.navigation
		if n.started {
			b.mu.Unlock()
			b.presentationMu.Unlock()
			r := b.joinRetainedTabNavigation(ctx, n)
			return &r, nil
		}
		n.started = true
		target.navigationIntent = n.operation
		n.guard = b.finalHomeGuard(intent)
		n.accepted = func() { b.recordFinalHomeIssued(intent, n.operation) }
		b.mu.Unlock()
		ctx = cef.WithAdditionalInputGuard(ctx, b.exactTabInputGuard(intent.key, intent.tabID))
		ctx = withRetainedTabNavigation(ctx, n)
		b.presentationMu.Unlock()
		// Ordinary sole-tab close retains both UI and native identity. Secure
		// last-close below instead waits for actual native/profile retirement.
		b.closePopupsWithTab(target.Handle, tabID, "final_tab_home")
		r := b.issueNavigation(withNavigationCause(tools.WithOrigin(ctx, b.toolbarOrigin), "final_tab_home"), bridge.BrowserActionNavigate, localBrowserHomeURL)
		b.finishFinalHomeNavigation(intent, r)
		b.log.Info("browser final tab Home navigation", "module", string(seam.ModuleBrowser), "receipt", true,
			"tab_id", tabID, "operation_id", r.OperationID, "outcome", r.Outcome, "error_code", r.ErrorCode)
		return &r, nil
	}
	if target.Pinned && len(b.tabs) > 1 {
		b.mu.Unlock()
		b.presentationMu.Unlock()
		return nil, fmt.Errorf("pinned browser tab must be unpinned before close")
	}
	wasActive := target.Handle == b.activeHandle
	handle, id := target.Handle, target.ID
	host := b.adapter.host
	b.mu.Unlock()
	b.presentationMu.Unlock()
	// The page is asked and may ask the person (Leave this page?); nothing here
	// waits for that. Its BeforeClose removes the tab (browsertab_close.go).
	return nil, b.requestTabClose(ctx, host, handle, id, wasActive)
}
func (b *browserWiring) setTabPinned(tabID string, pinned bool) error {
	return b.setTabPinnedContext(context.Background(), tabID, pinned)
}
func (b *browserWiring) setTabPinnedContext(ctx context.Context, tabID string, pinned bool) error {
	b.mu.Lock()
	if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	for _, tab := range b.tabs {
		if tab.ID == tabID {
			tab.Pinned = pinned
			tab.pinVersion++
			b.pinnedFirstLocked()
			b.mu.Unlock()
			b.log.Info("browser tab pin changed", "receipt", true, "module", string(seam.ModuleBrowser), "tab_id", tabID, "pinned", pinned)
			b.postState()
			b.saveLibrary()
			return nil
		}
	}
	b.mu.Unlock()
	return fmt.Errorf("browser tab not found")
}

// moveTab puts the tab at toIndex in the strip order; tabOrder is the one
// authority and the saved layout follows it.
func (b *browserWiring) moveTab(tabID string, toIndex int) error {
	return b.moveTabContext(context.Background(), tabID, toIndex)
}
func (b *browserWiring) moveTabContext(ctx context.Context, tabID string, toIndex int) error {
	b.mu.Lock()
	if err := b.admitOrdinaryMutationLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	from := -1
	for i, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil && tab.ID == tabID {
			from = i
			break
		}
	}
	if from < 0 {
		b.mu.Unlock()
		return fmt.Errorf("browser tab not found")
	}
	if toIndex < 0 || toIndex >= len(b.tabOrder) {
		n := len(b.tabOrder)
		b.mu.Unlock()
		return fmt.Errorf("tab position %d is outside the %d open tabs", toIndex, n)
	}
	if from == toIndex {
		b.mu.Unlock()
		return nil
	}
	handle := b.tabOrder[from]
	b.tabOrder = append(b.tabOrder[:from], b.tabOrder[from+1:]...)
	b.tabOrder = append(b.tabOrder, 0)
	copy(b.tabOrder[toIndex+1:], b.tabOrder[toIndex:])
	b.tabOrder[toIndex] = handle
	b.pinnedFirstLocked() // a tab cannot cross the pinned/unpinned boundary
	actual := 0
	for i, h := range b.tabOrder {
		if h == handle {
			actual = i
			break
		}
	}
	b.mu.Unlock()
	b.log.Info("browser tab moved", "receipt", true, "module", string(seam.ModuleBrowser), "tab_id", tabID, "from", from, "requested_to", toIndex, "to", actual)
	b.postState()
	b.saveLibrary()
	return nil
}

// moveTabBy moves a tab one place left (-1) or right (+1), never past the ends.
func (b *browserWiring) moveTabBy(tabID string, delta int) error {
	return b.moveTabByContext(context.Background(), tabID, delta)
}
func (b *browserWiring) moveTabByContext(ctx context.Context, tabID string, delta int) error {
	b.mu.Lock()
	at := -1
	for i, handle := range b.tabOrder {
		if tab := b.tabs[handle]; tab != nil && tab.ID == tabID {
			at = i
		}
	}
	n := len(b.tabOrder)
	b.mu.Unlock()
	if at < 0 {
		return fmt.Errorf("browser tab not found")
	}
	if at+delta < 0 || at+delta >= n {
		return nil
	}
	return b.moveTabContext(ctx, tabID, at+delta)
}
