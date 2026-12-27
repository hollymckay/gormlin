package main

// browser_restore_reselection_test.go -- CI regressions for two decisions that
// sit next to the deferred saved page but do not belong to it.
//
// D: a reselect of the same tab that already shows its own document (nil
// deferred) but whose presentation is not settled (not attached) still has to
// publish a fresh selection owner when the request is a prepared agent switch
// or when the owner already on the tab is an agent's claim. A settled (attached)
// reselect is the shortcut's no-op. Otherwise the person's reselection is represented by the agent's
// claim, and a later startup presentation yields to a claim the person never
// made. Only the owner is replaced: the committed tab keeps no pending page,
// borrows no activation or ticket, and the ordinary adoption of a tab that
// already has its own state is untouched. A prompt-owned selection is the
// person's own dialog presentation and keeps its owner.
//
// E/F: a CEF NavigateContext shim refusal (native_dispatch_rejected) and the
// native input-owner refusals are proof that nothing changed only when no
// effect started. They belong to the proven-refusal set so a refused explicit
// navigation does not retire the saved page a tab still holds unloaded; a
// refusal that may already have run (EffectStarted, effect_interrupted, an
// unlisted code) stays uncertain and still retires it.
//
// BrowserKey exposes no constructor and these cases carry the zero key, which
// is exactly the key the fixture tab has. The prepared switch stamp is the one
// prepareDeferredSwitch builds for that tab, never a hand-made stamp, and a
// restored activation here stops at the exact-native-identity refusal that
// follows the owner switchTab published under b.mu.

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

const reselectionExactIdentityRefusal = "exact native identity"

// reselectionTestWiring builds a wiring with no native host and a discarding
// logger: any native call a reselect must not make would panic.
func reselectionTestWiring(tabs ...*browserTabState) *browserWiring {
	b := &browserWiring{log: slog.New(slog.DiscardHandler)}
	b.adapter = &cefBrowserHost{} // host stays nil on purpose
	b.tabs = make(map[cef.Handle]*browserTabState, len(tabs))
	for _, tab := range tabs {
		b.tabs[tab.Handle] = tab
	}
	return b
}

// reselectionTestShownTab is a tab that already shows its own document, so it
// holds no saved page: its deferred tuple is nil and the page has committed.
func reselectionTestShownTab(id string, handle cef.Handle) *browserTabState {
	return &browserTabState{ID: id, Handle: handle, URL: "https://shown.example/" + id, Title: "Shown " + id}
}

// reselectionTestActive makes tab the logical active tab. attached says whether
// its presentation already landed, which is what the attached shortcut reads.
func reselectionTestActive(b *browserWiring, tab *browserTabState, attached bool) {
	b.tabOrder = []cef.Handle{tab.Handle}
	b.activeHandle = tab.Handle
	b.activeTabID = tab.ID
	b.attached = attached
}

// reselectionTestFreshOwner requires that the reselect replaced the earlier
// owner instead of reusing it, and that the new owner carries no activation:
// a hide debt may cross, an activation, ticket or adoption never does.
func reselectionTestFreshOwner(t *testing.T, tab *browserTabState, prior *browserTabRestoreState) *browserTabRestoreState {
	t.Helper()
	fresh := tab.selection
	if fresh == nil {
		t.Fatalf("same-tab reselect left the tab with no selection owner")
	}
	if fresh == prior {
		t.Fatalf("same-tab reselect kept the earlier owner %p, want a fresh owner", prior)
	}
	if fresh.activation != nil {
		t.Fatalf("fresh owner %p reused an activation %+v, want none to cross", fresh, fresh.activation)
	}
	return fresh
}

// A committed tab (nil deferred) that still carries an agent's claim: the
// person's reselect of that exact tab publishes its own owner, and the restored
// activation then stops at the exact-native-identity refusal of a keyless
// fixture. The earlier owner is never rewritten.
func TestSameTabCommittedReselectReplacesAgentClaim(t *testing.T) {
	tab := reselectionTestShownTab("tab-21", 21)
	claim := &browserTabRestoreState{activeID: tab.ID, agentClaim: true}
	tab.selection = claim
	b := reselectionTestWiring(tab)
	reselectionTestActive(b, tab, false) // logical active, presentation not attached
	err := b.switchTab(context.Background(), tab.ID)
	if err == nil || !strings.Contains(err.Error(), reselectionExactIdentityRefusal) {
		t.Fatalf("person reselect of a claimed committed tab returned %v, want the exact-native-identity refusal", err)
	}
	fresh := reselectionTestFreshOwner(t, tab, claim)
	if fresh.agentClaim {
		t.Fatalf("person reselect published an owner carrying the agent's claim")
	}
	if fresh.activeID != tab.ID || fresh.promptScope != 0 {
		t.Fatalf("person reselect owner names %q scope %d, want the ordinary owner of %q", fresh.activeID, fresh.promptScope, tab.ID)
	}
	if !claim.agentClaim || claim.activation != nil {
		t.Fatalf("person reselect rewrote the published agent claim: claim %v activation %v", claim.agentClaim, claim.activation)
	}
}

// The same reselect on a settled tab (presentation landed, nothing pending) is
// the attached shortcut's no-op: no work remains for a fresh owner to inherit,
// so the published owner stays exactly as it is and no native identity is
// demanded of a shown document.
func TestSameTabSettledReselectIsNoOp(t *testing.T) {
	tab := reselectionTestShownTab("tab-22", 22)
	claim := &browserTabRestoreState{activeID: tab.ID, agentClaim: true}
	tab.selection = claim
	b := reselectionTestWiring(tab)
	reselectionTestActive(b, tab, true)
	if err := b.switchTab(context.Background(), tab.ID); err != nil {
		t.Fatalf("settled reselect of a shown tab returned %v, want no load and no error", err)
	}
	if tab.selection != claim {
		t.Fatalf("settled reselect replaced the owner %p with %p, want the shortcut to leave it", claim, tab.selection)
	}
	if !claim.agentClaim || claim.activation != nil {
		t.Fatalf("settled reselect rewrote the published agent claim: claim %v activation %v", claim.agentClaim, claim.activation)
	}
	if tab.deferred != nil {
		t.Fatalf("settled reselect gave a shown tab a pending page: %+v", tab.deferred)
	}
	if !b.attached {
		t.Fatalf("settled reselect detached the tab it had nothing to show")
	}
}

// The reverse direction: an ordinary owner on a shown tab, then the agent's
// prepared switch_tab of that exact tab. The stamp prepareDeferredSwitch built
// names the tab's exact key and pending tuple, so the switch selects, and the
// owner it publishes carries the agent's claim without adopting the person's.
func TestSameTabPreparedAgentSwitchTakesClaim(t *testing.T) {
	tab := reselectionTestShownTab("tab-23", 23)
	prior := &browserTabRestoreState{activeID: tab.ID}
	tab.selection = prior
	b := reselectionTestWiring(tab)
	reselectionTestActive(b, tab, false)
	ctx, err := b.prepareDeferredSwitch(context.Background(), tab.ID)
	if err != nil {
		t.Fatalf("prepare switch_tab on a shown tab: %v", err)
	}
	if _, stamped := ctx.Value(browserDeferredSwitchKey{}).(browserDeferredSwitchStamp); !stamped {
		t.Fatalf("prepare switch_tab stamped no exact tab")
	}
	err = b.switchTab(ctx, tab.ID)
	if err == nil || !strings.Contains(err.Error(), reselectionExactIdentityRefusal) {
		t.Fatalf("agent switch of a shown tab returned %v, want the exact-native-identity refusal", err)
	}
	fresh := reselectionTestFreshOwner(t, tab, prior)
	if !fresh.agentClaim {
		t.Fatalf("agent switch state %p does not carry the agent's claim", fresh)
	}
	if fresh.activeID != tab.ID || fresh.promptScope != 0 {
		t.Fatalf("agent switch owner names %q scope %d, want the ordinary claim on %q", fresh.activeID, fresh.promptScope, tab.ID)
	}
	if prior.agentClaim {
		t.Fatalf("agent switch rewrote the person's published owner into a claim")
	}
}

// A prompt-owned selection is the person's own dialog presentation: reselecting
// that same tab under the same prompt scope keeps the prompt owner instead of
// replacing it, so a prompt attempt is never turned into a plain selection.
func TestSameTabPromptReselectKeepsItsOwner(t *testing.T) {
	tab := reselectionTestShownTab("tab-24", 24)
	scope := browserSelectionScope{id: 7}
	prompt := &browserTabRestoreState{activeID: tab.ID, promptScope: scope.id}
	tab.selection = prompt
	b := reselectionTestWiring(tab)
	reselectionTestActive(b, tab, false)
	ctx := context.WithValue(context.Background(), browserSelectionScopeKey{}, scope)
	err := b.switchTab(ctx, tab.ID)
	if err == nil || !strings.Contains(err.Error(), reselectionExactIdentityRefusal) {
		t.Fatalf("prompt reselect of a shown tab returned %v, want the exact-native-identity refusal", err)
	}
	if tab.selection != prompt {
		t.Fatalf("prompt reselect replaced the prompt owner %p with %p", prompt, tab.selection)
	}
	if prompt.promptScope != scope.id || prompt.activation != nil {
		t.Fatalf("prompt reselect rewrote the prompt owner: scope %d activation %v", prompt.promptScope, prompt.activation)
	}
}

// E/F: only a refusal the host proved started nothing preserves the saved page.
// The input-owner codes are listed with the exact EffectStarted each cef site
// reports: the pre-native guard refusal and a missing owner before the load
// started nothing; a failed native owner attempt and an interrupted waiter did.
func TestNavigationRefusalClassifiesInputOwnerRefusalsWithoutEffect(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		started bool
		want    bool
	}{
		{name: "input owner guard refused before native work", code: "input_owner_rejected", started: false, want: true},
		{name: "native input owner unavailable before the load", code: "native_input_owner_unavailable", started: false, want: true},
		{name: "input owner guard refused after the effect began", code: "input_owner_rejected", started: true, want: false},
		{name: "native input owner failed after the native attempt", code: "native_input_owner_unavailable", started: true, want: false},
		{name: "cef NavigateContext shim refusal", code: "native_dispatch_rejected", started: false, want: true},
		{name: "interrupted dispatch is never proof", code: "effect_interrupted", started: false, want: false},
		{name: "an unlisted code stays uncertain", code: "some_future_refusal", started: false, want: false},
		{name: "a completed navigation is not a refusal", code: "", started: false, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := navigationRefusedBeforeEffect(c.code, c.started); got != c.want {
				t.Fatalf("navigationRefusedBeforeEffect(%q, effect_started=%v) = %v, want %v", c.code, c.started, got, c.want)
			}
		})
	}
}
