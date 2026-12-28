package main

import (
	"log/slog"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const replayTestHomepage = "https://home.example/start"

// replayTestWiring carries only a logger: a diagnostic added to the replay path
// must not turn these assertions into a nil-log panic. There is no adapter, host,
// library store or native state here, because replayTab decides the saved tuple
// by inspection alone.
func replayTestWiring() *browserWiring {
	return &browserWiring{log: slog.New(slog.DiscardHandler)}
}

// deferredTestTab is a tab whose saved tuple is still a pending navigation: what
// it observed is about:blank and the title it shows is not the saved one.
func deferredTestTab(basis string) (*browserTabState, *deferredTabNavigation) {
	deferred := &deferredTabNavigation{key: cef.BrowserKey{}, url: "https://saved.example/target",
		title: "Saved target", basis: basis, ticket: &cef.DispatchTicket{}}
	return &browserTabState{ID: "tab-1", URL: "about:blank", Title: "about:blank", deferred: deferred}, deferred
}

// savedBasis is the basis a restore reads. An empty basis is a row saved before
// the field existed, and restore treats it as current.
func savedBasis(basis string) string {
	if basis == "" {
		return replayCurrent
	}
	return basis
}

// RAM restore R1: a tab closed while its saved navigation was still pending must
// replay the saved tuple, not the about:blank it had observed. The pending
// navigation carries a dispatch ticket; its presence must not delay or change
// the decision.
func TestReplayTabKeepsDeferredTupleOverObservedBlank(t *testing.T) {
	b := replayTestWiring()
	for _, basis := range []string{replayLastGet, replayHomepage, replayCurrent, ""} {
		name := basis
		if name == "" {
			name = "legacy_empty_basis"
		}
		t.Run(name, func(t *testing.T) {
			tab, deferred := deferredTestTab(basis)
			ticket := deferred.ticket
			snap := b.replayTab(tab, replayTestHomepage, seam.BrowserTab{ID: tab.ID, URL: tab.URL, Title: tab.Title})
			if snap.URL != deferred.url || snap.Title != deferred.title || savedBasis(snap.RestoreBasis) != savedBasis(basis) {
				t.Fatalf("replay tuple %q/%q basis %q, want %q/%q basis %q",
					snap.URL, snap.Title, snap.RestoreBasis, deferred.url, deferred.title, savedBasis(basis))
			}
			// The observed document is evidence of what the tab shows. Replay must
			// not rewrite it into the saved tuple.
			if tab.URL != "about:blank" || tab.Title != "about:blank" || tab.deferred != deferred || tab.frozenBasis != "" {
				t.Fatalf("replay rewrote the observed tab: url %q title %q deferred %p frozen basis %q",
					tab.URL, tab.Title, tab.deferred, tab.frozenBasis)
			}
			if deferred.basis != basis || deferred.ticket != ticket || deferred.url != "https://saved.example/target" {
				t.Fatalf("replay rewrote the pending navigation: url %q basis %q ticket %p",
					deferred.url, deferred.basis, deferred.ticket)
			}
		})
	}
}

// RAM restore R1: closing the tab retires its owner, its dispatch ticket and any
// later navigation, but the tuple the person saw must survive in the closed row.
func TestFreezeCloseReplayKeepsTupleAfterOwnerRetires(t *testing.T) {
	b := replayTestWiring()
	src := &browserTabState{ID: "tab-2", URL: "https://live.example/observed", Title: "Observed page",
		deferred: &deferredTabNavigation{key: cef.BrowserKey{}, url: "https://saved.example/closed",
			title: "Saved closed page", basis: replayLastGet, ticket: &cef.DispatchTicket{}},
		postReached:      true,
		lastGetURL:       "https://live.example/get",
		initialReplayURL: "https://initial.example/", initialReplayAccepted: true, initialReplayObserved: true}
	frozen := freezeCloseReplayLocked(src)
	if frozen.deferred != nil {
		t.Fatalf("frozen copy kept the pending navigation: %p", frozen.deferred)
	}
	if frozen.URL != "https://saved.example/closed" || frozen.Title != "Saved closed page" || frozen.frozenBasis != replayLastGet {
		t.Fatalf("frozen tuple %q/%q basis %q, want the saved tuple", frozen.URL, frozen.Title, frozen.frozenBasis)
	}
	// Replay state that describes the live document would override the saved
	// tuple on the ordinary path, so the copy drops it.
	if frozen.postReached || frozen.lastGetURL != "" || frozen.initialReplayURL != "" {
		t.Fatalf("frozen copy kept replay state that would override the saved tuple: post %v last GET %q initial %q",
			frozen.postReached, frozen.lastGetURL, frozen.initialReplayURL)
	}
	if src.deferred == nil || src.URL != "https://live.example/observed" || src.Title != "Observed page" ||
		!src.postReached || src.lastGetURL != "https://live.example/get" {
		t.Fatalf("source tab rewritten by the freeze: url %q title %q deferred %p post %v last GET %q",
			src.URL, src.Title, src.deferred, src.postReached, src.lastGetURL)
	}
	// The owner retires. A new document on the live tab must not change what the
	// frozen closed row replays.
	src.deferred, src.URL, src.Title = nil, "about:blank", ""
	snap := b.replayTab(&frozen, replayTestHomepage, seam.BrowserTab{ID: frozen.ID, Title: frozen.Title})
	if snap.URL != "https://saved.example/closed" || snap.Title != "Saved closed page" || snap.RestoreBasis != replayLastGet {
		t.Fatalf("frozen replay tuple %q/%q basis %q, want the saved tuple", snap.URL, snap.Title, snap.RestoreBasis)
	}
}

// A tab closed with nothing pending keeps the document it showed.
func TestFreezeCloseReplayKeepsObservedDocumentWithoutDeferred(t *testing.T) {
	src := &browserTabState{ID: "tab-3", URL: "https://live.example/page", Title: "Live page"}
	frozen := freezeCloseReplayLocked(src)
	if frozen.deferred != nil || frozen.URL != src.URL || frozen.Title != src.Title {
		t.Fatalf("frozen copy %q/%q deferred %p, want the observed document %q/%q",
			frozen.URL, frozen.Title, frozen.deferred, src.URL, src.Title)
	}
}

// RAM restore R1: the saved layout holds closed rows as URL, Title and basis.
// Reading them back into tab state and saving them again must keep the tuple
// unchanged, including a row saved before the basis field existed.
func TestClosedTabStatesRoundTripReplayTuple(t *testing.T) {
	b := replayTestWiring()
	closedAt := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	saved := []seam.BrowserTab{
		{ID: "closed-1", URL: "https://saved.example/last-get", Title: "Saved last GET",
			RestoreBasis: replayLastGet, ClosedAt: closedAt, CloseCause: "operator_close"},
		{ID: "closed-2", URL: "https://saved.example/home", Title: "Saved homepage",
			RestoreBasis: replayHomepage, ClosedAt: closedAt, CloseCause: "native_close"},
		{ID: "closed-3", URL: "https://saved.example/current", Title: "Saved current",
			RestoreBasis: replayCurrent, ClosedAt: closedAt},
		{ID: "closed-4", URL: "https://saved.example/legacy", Title: "Saved before the basis field",
			ClosedAt: closedAt},
	}
	states := closedTabStates(saved)
	if len(states) != len(saved) {
		t.Fatalf("closed rows %d, want %d", len(states), len(saved))
	}
	for i, want := range saved {
		state := states[i]
		if state.URL != want.URL || state.Title != want.Title || state.frozenBasis != want.RestoreBasis {
			t.Fatalf("row %s read back %q/%q basis %q, want %q/%q basis %q",
				want.ID, state.URL, state.Title, state.frozenBasis, want.URL, want.Title, want.RestoreBasis)
		}
		// A closed row is captured through the same replay rule as an open tab:
		// the caller supplies identity, title and the close fields; the rule
		// supplies URL and basis.
		snap := b.replayTab(&state, replayTestHomepage, seam.BrowserTab{ID: state.ID, Title: state.Title,
			Loading: state.Loading, Pinned: state.Pinned, ClosedAt: state.closedAt, CloseCause: state.closeCause})
		if snap.URL != want.URL || snap.Title != want.Title || savedBasis(snap.RestoreBasis) != savedBasis(want.RestoreBasis) {
			t.Fatalf("row %s round trip %q/%q basis %q, want %q/%q basis %q",
				want.ID, snap.URL, snap.Title, snap.RestoreBasis, want.URL, want.Title, savedBasis(want.RestoreBasis))
		}
		if !snap.ClosedAt.Equal(want.ClosedAt) || snap.CloseCause != want.CloseCause {
			t.Fatalf("row %s close fields %v/%q, want %v/%q",
				want.ID, snap.ClosedAt, snap.CloseCause, want.ClosedAt, want.CloseCause)
		}
	}
}

// Once the pending navigation settles or is abandoned the tab is an ordinary tab
// again: the address it is actually on is what a restore replays.
func TestReplayTabUsesObservedAddressAfterDeferredCleared(t *testing.T) {
	b := replayTestWiring()
	tab, _ := deferredTestTab(replayLastGet)
	tab.URL, tab.Title = "https://live.example/current", "Current page"
	tab.deferred = nil
	snap := b.replayTab(tab, replayTestHomepage, seam.BrowserTab{ID: tab.ID, URL: tab.URL, Title: tab.Title})
	if snap.URL != tab.URL || snap.Title != tab.Title || savedBasis(snap.RestoreBasis) != replayCurrent {
		t.Fatalf("replay after the pending navigation cleared: %q/%q basis %q, want %q/%q basis current",
			snap.URL, snap.Title, snap.RestoreBasis, tab.URL, tab.Title)
	}
	if tab.URL != "https://live.example/current" || tab.Title != "Current page" {
		t.Fatalf("replay rewrote the observed tab: %q/%q", tab.URL, tab.Title)
	}
}

// A saved tuple with no basis (a row saved before the field existed) is named
// current when frozen, so the closed row still carries the saved title into
// replay instead of the observed blank page's.
func TestFreezeCloseReplayNamesLegacyEmptyBasis(t *testing.T) {
	b := replayTestWiring()
	src, _ := deferredTestTab("")
	frozen := freezeCloseReplayLocked(src)
	if frozen.frozenBasis != replayCurrent {
		t.Fatalf("frozen basis %q, want %q", frozen.frozenBasis, replayCurrent)
	}
	snap := b.replayTab(&frozen, replayTestHomepage, seam.BrowserTab{ID: frozen.ID, Title: frozen.Title})
	if snap.URL != "https://saved.example/target" || snap.Title != "Saved target" || snap.RestoreBasis != replayCurrent {
		t.Fatalf("frozen legacy replay tuple %q/%q basis %q, want the saved tuple", snap.URL, snap.Title, snap.RestoreBasis)
	}
}
