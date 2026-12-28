package main

import (
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type browserTabState struct {
	ID                            string
	Handle                        cef.Handle
	Key                           cef.BrowserKey
	URL                           string
	Title                         string
	LoadError                     string
	loadErrorCode                 int64 // the net error LoadError reports; 0 when none
	Loading                       bool
	navCanGoBack, navCanGoForward bool // latest native LoadingState observation, also for background tabs
	Pinned                        bool
	// Secure is fixed at creation: the tab lives in the in-memory secure profile
	// (cef.SecureContext), and only sealed cookies outlive it; it saves no history.
	Secure                             bool
	Private                            bool
	AgentReadable                      bool
	agentAccessRevision                uint64
	privatePopupBlocked                bool
	ZoomPercent                        int          // the browser's current zoom for this tab, 0 until read
	FaviconURL                         string       // bounded shell-local image reference, "" until fetched
	faviconSource                      string       // the page-reported icon address FaviconURL came from
	faviconRequest                     *faviconRead // exact admitted metadata body; F owns its lifecycle
	NativeBrowserID                    int
	historyEntryID, pendingHistoryKind string
	pendingHistoryRequest              uint64
	pendingHistoryNavigation           bool
	lastHistoryAddress                 string
	openerHandle                       cef.Handle // the tab this one was opened from, by its page or its page menu
	// postReached: the current entry was reached with post data, so a GET of URL
	// would not reproduce it. lastGetURL is the newest address a GET reproduces.
	postReached                                                         bool
	lastGetURL                                                          string
	initialReplayURL                                                    string
	initialReplayAccepted, initialReplayObserved, initialReplayCanceled bool
	// deferred is the saved page a hidden startup-restored tab intends but has
	// not loaded; nil once it commits, is superseded or the tab is frozen.
	// frozenBasis is the saved restore basis carried by a frozen close snapshot.
	deferred    *deferredTabNavigation
	frozenBasis string
	// reopenSlot is 1 + the strip position the tab closed from, 0 when unknown
	// (a closed tab restored from the saved layout): reopen puts it back there.
	reopenSlot int
	// untouchedHome: this tab is the Home that replaced a closed last tab and has
	// shown nothing else since; reopen reuses it instead of adding a second tab.
	untouchedHome  bool
	find           *seam.BrowserFind // the tab's search in the find bar, nil when it has none; it stays while another tab shows
	homeIntent     *tabHomeIntent    // ordinary final-Home intent; never a native-close witness
	homeSettlement *tabHomeIntent    // one unresolved old snapshot, independent of future navigation authority
	homePrompt     *tabHomeIntent    // bounded exact prompt binding until answer/reset/document progress
	homeAddressSeq uint64
	pinVersion     uint64
	heldCause      string // why the shell gets a neutral label, "" while it gets the real one (browsersecure_withheld.go)
	reopenOrder    uint64
	// closedAt and closeCause are set when the tab enters the recently closed
	// list (insertClosedSnapshotLocked) and saved with it; see
	// layoutfile.ClosedTab. closeCause is who or what closed the tab.
	closedAt         time.Time
	closeCause       string
	reuseIntent      *tabHomeReuse
	titlePending     bool          // a new document committed and has not yet reported its own title
	navigationIntent seam.OpaqueID // latest explicit host intent, not a native document token
	adoption         *browserPopupAdoption
	creation         *browserTabCreation
	selection        *browserTabRestoreState
	reopenSource     seam.OpaqueID // identifies one process-local final-Home snapshot, not its live tab
	reopenAttempt    seam.OpaqueID // one claimed ordered snapshot; retained until native acceptance/refusal
	bookmark         tabBookmark   // the address-bar star, read from the bookmarks store (browserbookmark.go)
}

// deferredTabNavigation is one saved page a tab holds unloaded: the saved tuple
// chosen for the tab and the ticket that owns its load. The pointer identity is the
// authority; the tuple fields are never mutated after publication. Only ticket
// is assigned later, under browserWiring.mu, by activateDeferredTab when it
// queues the load or replaces a dispatch the host proved never began.
type deferredTabNavigation struct {
	key    cef.BrowserKey
	url    string
	title  string
	basis  string
	ticket *cef.DispatchTicket
	// pendingExplicit counts explicit navigations in flight against this saved
	// page, under browserWiring.mu.
	pendingExplicit int
}

// agentTitle is empty until the page has reported its own: Title is still that
// of the page the tab left.
func (t *browserTabState) agentTitle() string {
	if t.titlePending {
		return ""
	}
	return t.Title
}

func (b *browserWiring) activeTabLocked() *browserTabState { return b.tabs[b.activeHandle] }
func (b *browserWiring) tabSnapshotsLocked() []seam.BrowserTab {
	result := make([]seam.BrowserTab, 0, len(b.tabOrder))
	for _, handle := range b.tabOrder {
		tab := b.tabs[handle]
		if tab == nil {
			continue
		}
		result = append(result, b.publishedTabLocked(tab, seam.BrowserTab{ID: tab.ID, URL: tab.URL, Title: tab.Title, Loading: tab.Loading, Pinned: tab.Pinned, Secure: tab.Secure,
			Private: tab.Private, AgentReadable: tab.AgentReadable, PrivatePopupBlocked: tab.privatePopupBlocked,
			FaviconURL: tab.FaviconURL, ZoomPercent: tab.ZoomPercent, Bookmarked: tab.bookmark.onFor(tab.URL),
			CaptureWithheld: b.captureWithheldLocked(tab)}))
	}
	return result
}
