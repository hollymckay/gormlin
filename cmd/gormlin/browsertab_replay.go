package main

import (
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	browserlibrary "github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
)

// Replay bases: where a URL recorded for later replay came from.
const (
	replayCurrent  = "current"
	replayLastGet  = "last_get"
	replayHomepage = "homepage"
)

// noteAddressReplayable tracks, per address change, whether a GET reproduces
// the page. Callers hold b.mu.
func (t *browserTabState) noteAddressReplayable(address string, post bool) {
	if address != "" && address != "about:blank" {
		t.initialReplayObserved = true
	}
	t.postReached = post
	if !post && address != "" {
		t.lastGetURL = address
	}
}

// replayPlan is one tab's replay decision: the URL to reopen at, the title saved
// with it, its basis, and the current entry skipped when URL came out of the
// ordinary rules. saved says URL and title came from a tuple the tab already
// chose for replay, so title is that URL's title, not the live child's.
type replayPlan struct {
	url, title, basis string
	skipped           string
	saved             bool
}

// savedReplay is a tuple the tab already chose for replay before its live child
// moved on: a deferred live tuple while a pending startup replay owns that
// child, or a closed snapshot frozen by freezeCloseReplayLocked. The recorded
// URL was GET-reproducible when it was chosen, so a later POST in the live
// child does not invalidate it; an empty basis reads as current.
func (t *browserTabState) savedReplay() (replayPlan, bool) {
	if d := t.deferred; d != nil && d.url != "" {
		basis := d.basis
		if basis == "" {
			basis = replayCurrent
		}
		return replayPlan{url: d.url, title: d.title, basis: basis, saved: true}, true
	}
	if t.frozenBasis != "" && t.URL != "" {
		return replayPlan{url: t.URL, title: t.Title, basis: t.frozenBasis, saved: true}, true
	}
	return replayPlan{}, false
}

// planReplay is the one rule for every URL recorded to be replayed as a GET
// (saved open tabs, saved and live closed tabs): a tuple already chosen for
// replay, else the current address when a GET reproduces it, else the tab's
// last GET-reached address, else the homepage. skipped is "current_entry_post"
// when the current address was passed over.
func (t *browserTabState) planReplay(homepage string) replayPlan {
	if pending := t.homeSettlement; pending != nil && !pending.resolved && !pending.snapshot.untouchedHome && localHomeAddress(t.URL) {
		// The only prior page remains restart intent until retained acceptance
		// is known. This does not rewrite the observed live document as loaded.
		return pending.snapshot.planReplay(homepage)
	}
	if plan, ok := t.savedReplay(); ok {
		return plan
	}
	if !t.postReached {
		if t.initialReplayAccepted && !t.initialReplayObserved && t.initialReplayURL != "" {
			return replayPlan{url: t.initialReplayURL, basis: replayCurrent}
		}
		return replayPlan{url: t.URL, basis: replayCurrent}
	}
	if t.lastGetURL != "" {
		return replayPlan{url: t.lastGetURL, basis: replayLastGet, skipped: "current_entry_post"}
	}
	if homepage == "" {
		homepage = "about:blank"
	}
	return replayPlan{url: homepage, basis: replayHomepage, skipped: "current_entry_post"}
}

// replayTarget is planReplay's address view for callers that only reopen a URL
// (browsertab_reopen.go).
func (t *browserTabState) replayTarget(homepage string) (url, basis, skipped string) {
	plan := t.planReplay(homepage)
	return plan.url, plan.basis, plan.skipped
}

// freezeCloseReplayLocked is a closing tab's replay tuple: a shallow copy by
// value, so the caller owns it while the live child keeps navigating. A
// deferred saved tuple (a pending startup replay owns the live child) becomes
// the copy's URL, Title and frozenBasis, and the copy stops pointing at that
// child's in-flight dispatch, ticket, entry and observations. The caller clears
// the other pointers it knows about; the source is never mutated. Live pointer
// identity stays the authority for its own tab under b.mu.
func freezeCloseReplayLocked(t *browserTabState) browserTabState {
	closed := *t
	if d := t.deferred; d != nil {
		closed.deferred = nil
		if d.url == "" {
			// Nothing saved to freeze (savedReplay ignores it too): keep the observed document.
			return closed
		}
		basis := d.basis
		if basis == "" {
			// A row saved before the basis field existed: name it now, so the
			// frozen copy still carries this title into replay.
			basis = replayCurrent
		}
		closed.URL, closed.Title, closed.frozenBasis = d.url, d.title, basis
		closed.initialReplayURL = ""
		closed.initialReplayAccepted, closed.initialReplayObserved, closed.initialReplayCanceled = false, false, false
		closed.postReached, closed.lastGetURL = false, ""
	}
	return closed
}

func (b *browserWiring) configuredHomepage() string {
	if b.homepage == nil {
		return ""
	}
	url, _ := b.homepage()
	return url
}

// replayTab is the persisted form of one tab: its replay URL, saved title and
// basis.
func (b *browserWiring) replayTab(t *browserTabState, homepage string, snap seam.BrowserTab) seam.BrowserTab {
	plan := t.planReplay(homepage)
	snap.URL, snap.RestoreBasis = plan.url, plan.basis
	if plan.saved {
		// The saved title belongs to the saved URL; the live child's own title
		// (whatever replaced the pending startup page) is not that page's title.
		snap.Title = plan.title
	} else if plan.skipped != "" && !t.Secure {
		b.log.Debug("browser tab replay url chosen", "module", string(seam.ModuleBrowser), "tab_id", t.ID,
			"restore_basis", plan.basis, "skipped_cause", plan.skipped, "replay_url", shell.RedactNavigationURL(plan.url))
	}
	return snap
}

// restoreBasisAttrs are the receipt fields that explain, at the restore
// decision point, which URL a saved tab reopens on and why. A basis older than
// the field reads as current.
func restoreBasisAttrs(tab seam.BrowserTab) []any {
	basis := tab.RestoreBasis
	if basis == "" {
		basis = replayCurrent
	}
	attrs := []any{"restore_basis", basis}
	if basis != replayCurrent {
		attrs = append(attrs, "skipped_cause", "current_entry_post")
	}
	return attrs
}

// captureSession is the session snapshot headed for the saved layout. Every tab
// URL in it, open or closed, passes through planReplay: this is the point
// where URLs are recorded for later replay as a GET. The returned map holds
// each captured open tab's native key, and is present only while a published
// startup restart is still incomplete; an ordinary save returns a nil map and
// allocates nothing.
func (b *browserWiring) captureSession(homepage string) (browserlibrary.Snapshot, map[string]cef.BrowserKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Short published startup state only: release the restart mutex before the
	// traversal, so nothing below waits on the startup stage's owner.
	b.startupRestart.mu.Lock()
	startupPending := b.startupRestart.published && !b.startupRestart.complete
	b.startupRestart.mu.Unlock()
	var keys map[string]cef.BrowserKey
	if startupPending {
		keys = make(map[string]cef.BrowserKey, len(b.tabOrder))
	}
	// Secure tabs, open or closed, and their answers never reach the layout:
	// only history and the sealed cookie jar outlive them.
	snapshot := browserlibrary.Snapshot{History: append([]seam.BrowserHistoryEntry(nil), b.history...)}
	for _, tab := range b.tabs {
		b.reconcileHomeSettlementLocked(tab)
	}
	secureIDs := map[string]struct{}{}
	open := b.tabSnapshotsLocked()
	for i, tab := range open {
		if tab.Secure || tab.Private {
			secureIDs[tab.ID] = struct{}{}
			continue
		}
		live := b.tabByIDLocked(tab.ID)
		open[i] = b.replayTab(live, homepage, tab)
		if keys != nil && live != nil {
			keys[tab.ID] = live.Key
		}
	}
	snapshot.Tabs, snapshot.ActiveID = persistableTabs(open, b.activeTabID)
	for i := range b.closedTabs {
		tab := &b.closedTabs[i]
		if tab.Secure || tab.Private {
			secureIDs[tab.ID] = struct{}{}
			continue
		}
		snapshot.Closed = append(snapshot.Closed, b.replayTab(tab, homepage,
			seam.BrowserTab{ID: tab.ID, Title: tab.Title, Loading: tab.Loading, Pinned: tab.Pinned,
				ClosedAt: tab.closedAt, CloseCause: tab.closeCause}))
	}
	for _, answer := range b.answers {
		if _, secure := secureIDs[answer.TabID]; !secure {
			snapshot.Answers = append(snapshot.Answers, answer)
		}
	}
	for id := range b.closedAnswers {
		snapshot.ClosedAnswers = append(snapshot.ClosedAnswers, id)
	}
	return snapshot, keys
}

func (b *browserWiring) tabByIDLocked(id string) *browserTabState {
	for _, t := range b.tabs {
		if t.ID == id {
			return t
		}
	}
	return nil
}
