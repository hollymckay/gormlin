package main

// browser_deferred_explicit_test.go -- deterministic interleavings of explicit
// navigations settling against a tab's saved page, and the pure decisions the
// saved-page handoff rests on. BrowserKey has no constructor outside cef, so the
// claims are built directly with the zero key (Handle 0): the end helper never
// requires a valid key, only that tab, key and tuple still match.

import "testing"

// explicitTestTab holds one saved page with n explicit claims in flight, as
// beginDeferredExplicitLocked leaves it.
func explicitTestTab(n int) (*browserWiring, *browserTabState, []*deferredExplicitNavigation) {
	tab := handoffTestDeferredTab("tab-e", 0)
	tab.deferred.pendingExplicit = n
	tab.initialReplayCanceled = true
	b := handoffTestWiring(tab)
	claims := make([]*deferredExplicitNavigation, n)
	for i := range claims {
		claims[i] = &deferredExplicitNavigation{key: tab.Key, d: tab.deferred}
	}
	return b, tab, claims
}

func settleExplicit(b *browserWiring, ex *deferredExplicitNavigation, noEffect bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.endDeferredExplicitLocked(ex, noEffect)
}

// Two overlapping refusals: only the last one gives the saved page back.
func TestExplicitRefusalsRestoreSavedPageOnlyAfterLastClaim(t *testing.T) {
	b, tab, claims := explicitTestTab(2)
	d := tab.deferred
	if settleExplicit(b, claims[0], true) || !tab.initialReplayCanceled || tab.deferred != d || d.pendingExplicit != 1 {
		t.Fatalf("first refusal restored with a claim still pending: canceled %v pending %d", tab.initialReplayCanceled, d.pendingExplicit)
	}
	if settleExplicit(b, claims[1], true) || tab.initialReplayCanceled || tab.deferred != d || d.pendingExplicit != 0 {
		t.Fatalf("last refusal did not restore: canceled %v deferred %v pending %d", tab.initialReplayCanceled, tab.deferred, d.pendingExplicit)
	}
}

// A refusal that settles after another command took effect never resurrects the
// page the success retired.
func TestExplicitRefusalAfterSuccessDoesNotResurrect(t *testing.T) {
	b, tab, claims := explicitTestTab(2)
	if !settleExplicit(b, claims[0], false) {
		t.Fatalf("a successful explicit navigation did not retire the saved page for a save")
	}
	if tab.deferred != nil || !tab.initialReplayCanceled {
		t.Fatalf("success left the saved page: deferred %v canceled %v", tab.deferred, tab.initialReplayCanceled)
	}
	if settleExplicit(b, claims[1], true) || tab.deferred != nil || !tab.initialReplayCanceled {
		t.Fatalf("a later refusal resurrected the saved page: deferred %v canceled %v", tab.deferred, tab.initialReplayCanceled)
	}
}

// Success after a refusal retires it as well: the page is not given back while
// another command may still take effect.
func TestExplicitSuccessAfterRefusalRetires(t *testing.T) {
	b, tab, claims := explicitTestTab(2)
	if settleExplicit(b, claims[0], true) || tab.deferred == nil || !tab.initialReplayCanceled {
		t.Fatalf("refusal with a claim pending changed the tab: deferred %v canceled %v", tab.deferred, tab.initialReplayCanceled)
	}
	if !settleExplicit(b, claims[1], false) || tab.deferred != nil || !tab.initialReplayCanceled {
		t.Fatalf("success did not retire: deferred %v canceled %v", tab.deferred, tab.initialReplayCanceled)
	}
}

// A claim whose tuple was replaced (a newer saved page for the same tab) neither
// restores nor retires the newer one.
func TestExplicitClaimOnReplacedTupleChangesNothing(t *testing.T) {
	b, tab, claims := explicitTestTab(1)
	newer := &deferredTabNavigation{key: tab.Key, url: "https://saved.example/newer"}
	tab.deferred = newer
	if settleExplicit(b, claims[0], true) || settleExplicit(b, claims[0], false) {
		t.Fatalf("a claim on a replaced tuple queued a save")
	}
	if tab.deferred != newer || !tab.initialReplayCanceled || newer.pendingExplicit != 0 {
		t.Fatalf("a claim on a replaced tuple changed the newer one: %+v canceled %v", newer, tab.initialReplayCanceled)
	}
}

// Only a refusal the host settled before execution proves no effect. A waiter
// that gave up first reports effect_interrupted with EffectStarted false while the
// request may still run (cef DispatchTicket.Wait), which is uncertain.
func TestNavigationRefusedBeforeEffectExcludesUncertain(t *testing.T) {
	for _, code := range []string{"queue_full", "shutting_down", "host_unavailable", "cancelled_before_start",
		"dispatch_timeout", "native_dispatch_rejected", "no_history", "renderer_gone"} {
		if !navigationRefusedBeforeEffect(code, false) {
			t.Errorf("settled refusal %q not treated as proven no-effect", code)
		}
		if navigationRefusedBeforeEffect(code, true) {
			t.Errorf("refusal %q with the effect started treated as no-effect", code)
		}
	}
	for _, code := range []string{"", "effect_interrupted", "native_dispatch_failed", "native_effect_uncertain",
		"retained_navigation_pending", "target_already_gone", "agent_browser_gone", "unknown_action"} {
		if navigationRefusedBeforeEffect(code, false) {
			t.Errorf("code %q with EffectStarted false treated as proven no-effect", code)
		}
	}
}

// The startup stage steps aside only for a person's or an agent's claim.
func TestStartupYieldCause(t *testing.T) {
	cursor := &browserTabRestoreState{}
	cases := []struct {
		name     string
		selected *browserTabRestoreState
		want     string
	}{
		{"none", nil, ""},
		{"cursor", cursor, ""},
		{"ordinary", &browserTabRestoreState{activeID: "t"}, ""},
		{"prompt", &browserTabRestoreState{promptScope: 3}, "prompt_selection"},
		{"agent", &browserTabRestoreState{agentClaim: true}, "other_agent_claim"},
		{"prompt and agent", &browserTabRestoreState{promptScope: 3, agentClaim: true}, "prompt_selection"},
	}
	for _, c := range cases {
		if got := startupYieldCause(c.selected, cursor); got != c.want {
			t.Errorf("%s: yield cause %q, want %q", c.name, got, c.want)
		}
	}
}
