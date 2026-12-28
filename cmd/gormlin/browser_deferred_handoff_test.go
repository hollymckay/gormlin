package main

// browser_deferred_handoff_test.go -- CI regressions for the handoff between a
// person's or an agent's own claim on a saved-page tab and the startup cursor.
// A hidden startup-restored tab holds its saved page as intent only
// (deferredTabNavigation) and shows about:blank; selecting it hands the tab to a
// selection owner (browserTabRestoreState) that loads that page under its own
// rules. These tests decide the handoff on published state alone, with a nil
// adapter host, so a host call the startup yield should never make would panic:
// the cursor must not resume, replace or clear a claim it did not make
// (agentClaim, promptScope), a prompt selection never loads, and a stale agent
// stamp or another caller's claim is never selected or borrowed.
//
// BrowserKey's fields are unexported and cef exposes no constructor, so cases here
// carry the zero key. The startup yield is decided before native identity is
// required, so those cases still reach the decision under test; switchTab stops at
// the identity check after publishing its state, and each case requires exactly
// that error, never an unrelated one.

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// handoffTestWiring builds a wiring with no native host and a discarding logger.
// No library store, shell or router: a stage that reached for one would panic.
func handoffTestWiring(tabs ...*browserTabState) *browserWiring {
	b := &browserWiring{log: slog.New(slog.DiscardHandler)}
	b.adapter = &cefBrowserHost{} // host stays nil on purpose (see the file comment)
	b.tabs = make(map[cef.Handle]*browserTabState, len(tabs))
	for _, tab := range tabs {
		b.tabs[tab.Handle] = tab
	}
	return b
}

// handoffTestDeferredTab is a hidden startup-restored tab: it shows about:blank
// and holds its saved page as a pending navigation with no dispatch yet.
func handoffTestDeferredTab(id string, handle cef.Handle) *browserTabState {
	return &browserTabState{ID: id, Handle: handle, URL: "about:blank", Title: "New tab",
		deferred: &deferredTabNavigation{key: cef.BrowserKey{}, url: "https://saved.example/" + id,
			title: "Saved " + id, basis: replayCurrent}}
}

// handoffTestShownTab is an ordinary tab already showing its own document.
func handoffTestShownTab(id string, handle cef.Handle) *browserTabState {
	return &browserTabState{ID: id, Handle: handle, URL: "https://live.example/" + id, Title: "Live " + id}
}

// handoffTestSelect makes tab the visible, attached active tab.
func handoffTestSelect(b *browserWiring, tab *browserTabState) {
	b.tabOrder = []cef.Handle{tab.Handle}
	b.activeHandle = tab.Handle
	b.activeTabID = tab.ID
	b.attached = true
}

// handoffTestStamp is exactly what prepareDeferredSwitch puts in an agent
// switch_tab's context for the tab it inspected.
func handoffTestStamp(tab *browserTabState) context.Context {
	return context.WithValue(context.Background(), browserDeferredSwitchKey{},
		browserDeferredSwitchStamp{key: tab.Key, deferred: tab.deferred})
}

// The startup cursor witnesses the presentation of the tab it selected. When the
// agent already claimed that exact tab (switch_tab prepared it), the cursor has no
// authority over the claim: it must not resume it under the startup context, not
// replace it, and not clear the tab selection.
func TestStartupPresentationYieldsToAgentClaim(t *testing.T) {
	tab := handoffTestDeferredTab("tab-2", 2)
	selected := &browserTabRestoreState{activeID: tab.ID, agentClaim: true} // host nil
	tab.selection = selected
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	if deferred := tab.deferred; deferred == nil || deferred.ticket != nil {
		t.Fatalf("precondition: pending navigation %+v, want one ticketless saved page", deferred)
	}
	// Yielding must return nil: finishStartupBrowser returns this stage's error
	// before persistence begins (browser_startup_complete.go).
	if err := b.ensureStartupPresentation(context.Background()); err != nil {
		t.Fatalf("startup presentation of an agent claim returned %v, want a nil yield", err)
	}
	if b.persistence.startupPresentation != nil {
		t.Fatalf("startup cursor retained its own owner over an agent claim: %p", b.persistence.startupPresentation)
	}
	if tab.selection != selected {
		t.Fatalf("startup presentation replaced the agent claim %p with %p", selected, tab.selection)
	}
	if selected.activation != nil {
		t.Fatalf("startup presentation resumed the agent claim: activation %+v", selected.activation)
	}
	if !b.attached || b.reason != "" || b.stateError != "" {
		t.Fatalf("startup presentation rewrote presentation state for another owner: attached %v reason %q error %q",
			b.attached, b.reason, b.stateError)
	}
	if tab.deferred == nil || tab.deferred.ticket != nil {
		t.Fatalf("startup presentation issued the deferred load: pending %+v", tab.deferred)
	}
}

// A prompt-owned selection (promptScope != 0) is the person's, not the startup
// cursor's: the cursor yields without installing an owner over it, so nothing it
// does can turn into a GET of the saved page or take the person's page away.
func TestStartupPresentationYieldsToPromptSelection(t *testing.T) {
	tab := handoffTestDeferredTab("tab-3", 3)
	selected := &browserTabRestoreState{activeID: tab.ID, promptScope: 11} // host nil
	tab.selection = selected
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	d := tab.deferred
	if err := b.ensureStartupPresentation(context.Background()); err != nil {
		t.Fatalf("startup presentation of a prompt selection returned %v, want a nil yield", err)
	}
	if b.persistence.startupPresentation != nil {
		t.Fatalf("startup cursor retained its own owner over a prompt selection: %p", b.persistence.startupPresentation)
	}
	if tab.selection != selected || selected.promptScope != 11 {
		t.Fatalf("startup presentation rewrote the prompt claim: selection %p prompt scope %d",
			tab.selection, selected.promptScope)
	}
	if selected.activation != nil {
		t.Fatalf("startup presentation resumed the prompt selection: activation %+v", selected.activation)
	}
	if d.ticket != nil {
		t.Fatalf("startup presentation dispatched the prompt tab's saved page: ticket %p", d.ticket)
	}
	if !b.attached {
		t.Fatalf("startup presentation cleared the person's attachment")
	}
}

// The activation entry point is the one place a pending saved page becomes a
// load. A prompt-owned selection never reaches it, and the tuple is untouched.
func TestActivateDeferredTabPromptSelectionNeverLoads(t *testing.T) {
	tab := handoffTestDeferredTab("tab-4", 4)
	selected := &browserTabRestoreState{activeID: tab.ID, promptScope: 4}
	tab.selection = selected
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	d := tab.deferred
	if err := b.activateDeferredTab(context.Background(), nil, tab.Key, selected); err != nil {
		t.Fatalf("prompt selection activation: %v, want no load and no error", err)
	}
	if d.ticket != nil {
		t.Fatalf("prompt selection activation issued a load: ticket %p", d.ticket)
	}
	if tab.deferred != d || tab.selection != selected || tab.URL != "about:blank" {
		t.Fatalf("prompt selection activation rewrote the tab: pending %p selection %p url %q",
			tab.deferred, tab.selection, tab.URL)
	}
}

// Without a native host there is no load to issue, and an ordinary selection must
// hear that: nil would leave the saved page pending with nothing waiting on it.
func TestActivateDeferredTabRefusesWithoutNativeHost(t *testing.T) {
	tab := handoffTestDeferredTab("tab-5", 5)
	selected := &browserTabRestoreState{activeID: tab.ID}
	tab.selection = selected
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	d := tab.deferred
	if err := b.activateDeferredTab(context.Background(), nil, tab.Key, selected); err == nil {
		t.Fatalf("ordinary selection activation without a host returned no error")
	}
	if d.ticket != nil {
		t.Fatalf("activation without a host recorded a ticket: %p", d.ticket)
	}
}

// A stamp that still names this tab and this exact pending tuple selects the tab
// the agent inspected.
func TestDeferredSwitchStampAcceptsPreparedTab(t *testing.T) {
	tab := handoffTestDeferredTab("tab-6", 6)
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	if err := b.checkDeferredSwitchLocked(handoffTestStamp(tab), tab); err != nil {
		t.Fatalf("prepared switch refused: %v", err)
	}
}

// The tab's saved page was replaced between the agent's check and its selection,
// so the rules that were applied belong to a page it is not now selecting.
func TestDeferredSwitchStampRefusesReplacedPendingPage(t *testing.T) {
	tab := handoffTestDeferredTab("tab-7", 7)
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	ctx := handoffTestStamp(tab)
	tab.deferred = &deferredTabNavigation{key: tab.Key, url: "https://other.example/unchecked", title: "Unchecked", basis: replayCurrent}
	if err := b.checkDeferredSwitchLocked(ctx, tab); err == nil {
		t.Fatalf("switch accepted a replaced pending page: %+v", tab.deferred)
	}
}

// The saved page committed or was superseded between the check and the selection.
// The stamp named a pending navigation the tab no longer has, so it is stale.
func TestDeferredSwitchStampRefusesRetiredPendingPage(t *testing.T) {
	tab := handoffTestDeferredTab("tab-8", 8)
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	ctx := handoffTestStamp(tab)
	tab.deferred = nil
	tab.URL, tab.Title = "https://saved.example/tab-8", "Saved tab-8"
	if err := b.checkDeferredSwitchLocked(ctx, tab); err == nil {
		t.Fatalf("switch accepted a stamp whose pending page retired")
	}
}

// The tab itself can be gone between the check and the selection.
func TestDeferredSwitchStampRefusesRetiredTab(t *testing.T) {
	tab := handoffTestDeferredTab("tab-9", 9)
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	if err := b.checkDeferredSwitchLocked(handoffTestStamp(tab), nil); err == nil {
		t.Fatalf("switch accepted a stamp with no target tab")
	}
}

// Every caller that is not the agent's switch_tab route (strip, keyboard,
// toolbar) selects without a stamp and is not subject to the stamp's checks.
func TestDeferredSwitchWithoutStampSelectsAsBefore(t *testing.T) {
	tab := handoffTestDeferredTab("tab-10", 10)
	b := handoffTestWiring(tab)
	handoffTestSelect(b, tab)
	if err := b.checkDeferredSwitchLocked(nil, tab); err != nil {
		t.Fatalf("selection without a context: %v", err)
	}
	if err := b.checkDeferredSwitchLocked(context.Background(), tab); err != nil {
		t.Fatalf("selection without a stamp: %v", err)
	}
	// A replaced page is still selectable by a caller that made no promise about it.
	tab.deferred = nil
	if err := b.checkDeferredSwitchLocked(context.Background(), tab); err != nil {
		t.Fatalf("stampless selection after the saved page retired: %v", err)
	}
}

// An agent's switch_tab on a tab holding its saved page creates the state that owns
// the load; it carries the agent's claim, taken from the exact tab it prepared.
func TestAgentSwitchMarksNewSelectionClaim(t *testing.T) {
	x := handoffTestShownTab("tab-11", 11)
	y := handoffTestDeferredTab("tab-12", 12)
	b := handoffTestWiring(x, y)
	b.tabOrder = []cef.Handle{x.Handle, y.Handle}
	b.activeHandle = x.Handle
	b.activeTabID = x.ID
	b.attached = true
	if err := b.switchTab(handoffTestStamp(y), y.ID); err == nil || !strings.Contains(err.Error(), "exact native identity") {
		t.Fatalf("agent switch of a deferred tab returned %v, want the zero-key identity refusal", err)
	}
	state := y.selection
	if state == nil {
		t.Fatalf("agent switch created no selection owner for the saved page")
	}
	if !state.agentClaim {
		t.Fatalf("agent switch state %+v does not carry the agent's claim", state)
	}
	if state.promptScope != 0 || state.activeID != y.ID {
		t.Fatalf("agent switch state %+v, want an ordinary claim on %q", state, y.ID)
	}
}

// The same switch by a person carries no stamp, so it creates an ordinary state
// without a claim. A published claim is immutable: the person's selection never
// rewrites, or inherits, the agent's.
func TestHumanSwitchNeverBorrowsAgentClaim(t *testing.T) {
	x := handoffTestShownTab("tab-13", 13)
	y := handoffTestDeferredTab("tab-14", 14)
	y.selection = &browserTabRestoreState{activeID: y.ID, agentClaim: true}
	prior := y.selection
	b := handoffTestWiring(x, y)
	b.tabOrder = []cef.Handle{x.Handle, y.Handle}
	b.activeHandle = x.Handle
	b.activeTabID = x.ID
	b.attached = true
	if err := b.switchTab(context.Background(), y.ID); err == nil || !strings.Contains(err.Error(), "exact native identity") {
		t.Fatalf("person switch of a deferred tab returned %v, want the zero-key identity refusal", err)
	}
	state := y.selection
	if state == nil {
		t.Fatalf("person switch created no selection owner for the saved page")
	}
	if state == prior {
		t.Fatalf("person switch reused the agent's published claim %p", prior)
	}
	if state.agentClaim {
		t.Fatalf("person switch state %+v borrowed the agent's claim", state)
	}
	if prior.agentClaim != true {
		t.Fatalf("person switch rewrote the published claim: %+v", prior)
	}
}
