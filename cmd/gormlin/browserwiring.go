package main

// browserwiring.go -- composition of the browser capability.
// Uses the Browser view attached by the CEF-owned shell, the browser tool
// family's registration, the ONE consumer of cef.Host.Events() and its
// fan-out, gormlin.browser.state.v1 posting, and the stage-rect handler.
//
// FAN-OUT OWNERSHIP: cef.Host delivers every engine event on a single
// channel. One goroutine routes observations to the toolbar and the legacy
// reaction-event port. Native read replies settle directly in cef.Host and
// never pass through console messages or this lossy observation fan-out.
//
// STATE OWNERSHIP: mu guards attached/url/title/reason. Writers: Start (the
// caller goroutine, once) and fanout (its own goroutine). Readers: postState
// under mu (copies, then posts outside the lock through the CEF page channel).
// Router and adapter are written before Start returns and never
// change after, read-only thereafter.

import (
	"context"
	"log/slog"

	"sync"
	"sync/atomic"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/browser/answersave"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	browserlibrary "github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/browser/ownership"
	"github.com/jeffpierce/gormlin/internal/browser/readsnap"
	"github.com/jeffpierce/gormlin/internal/egress"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/shell"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolswebsearch "github.com/jeffpierce/gormlin/internal/tools/websearch"
	"github.com/jeffpierce/gormlin/internal/webmcp"
)

type browserTargetBindingKey struct{}

type browserTargetBinding struct {
	handle     cef.Handle
	targetID   string
	generation uint64
}

func withBrowserTarget(ctx context.Context, binding browserTargetBinding) context.Context {
	return context.WithValue(ctx, browserTargetBindingKey{}, binding)
}

func browserTargetFromContext(ctx context.Context) (browserTargetBinding, bool) {
	binding, ok := ctx.Value(browserTargetBindingKey{}).(browserTargetBinding)
	return binding, ok
}

type browserWiring struct {
	startupRestart browserStartupRestartState
	startupState   browserStartupState
	tabRestore     browserTabRestoreState
	closeMu        sync.Mutex
	closeAttempt   *cef.ShutdownAttempt
	closeDeclined  bool
	closeRevision  uint64
	closeJoin      *browserWriterJoin
	persistence    browserPersistenceState
	closeStatus    *seam.BrowserCloseStatus
	// externalOpenSeq counts links the OS handed this host (Gormlin as the default
	// browser); the page reveals the Browser stage when it changes. Guarded by mu.
	externalOpenSeq uint64

	privateExtensionNotice string // projected through BrowserState.Error, guarded by mu

	ownership       *ownership.Authority
	ownerStore      *ownership.Store
	ownerEndpoint   seam.SurfaceEndpoint
	cancelOperation func(context.Context, seam.OpaqueID) (seam.CancelOutcome, error)
	answerValidator func(context.Context, seam.SurfaceEndpoint, seam.BrowserAnswerReference) error
	answerPalace    *answersave.Coordinator
	answerPrime     func(context.Context, seam.SurfaceEndpoint, string, bool) (seam.BrowserAnswerPrimeState, error)
	focusAddress    func(context.Context) error
	gate            Gate
	secureReach     secureReach // nil: SSO not configured (browsersecure_reach.go)
	secure          secureState // secure tabs' cookies, notices and capture state (browsersecure_tab.go)
	sh              *shell.Shell
	log             *slog.Logger

	// readSnaps: read_page / read_accessibility_tree snapshots (browser_readsnap.go)
	readSnaps *readsnap.Store

	// Set once between construction and Start; read-only afterwards.
	router       *bridge.Router
	adapter      *cefBrowserHost
	webmcpConfig webmcp.Config   // durable homes, set before Start (window_normal_browser.go)
	webmcp       *webmcp.Service // built in Start before any reader runs (browser_webmcp.go)
	fetchPumps   browserFetchPumps
	webSearch    func(toolswebsearch.PageLoader) tools.RichHandler // web_search with this browser for its fallback
	siteBlocks   browserSiteBlocks
	siteGate     *siteGate                 // agent-driven tabs' site rules (browser_site_gate.go)
	siteRelays   *siteRelays               // their connections (browser_site_relay_profile.go)
	siteRules    atomic.Pointer[siteRules] // kept current by configureSiteRules
	headless     *headlessBrowsers         // retained pool publication/cleanup owners
	// fileGateEpoch ends every file navigation gate set before it moved
	// (browser_document.go): the person has the browser again.
	fileGateEpoch atomic.Uint64

	stopFanout         context.CancelFunc
	fanoutDone         chan struct{}
	observationChanged chan struct{}

	postMu              sync.Mutex // orders complete snapshots through publication
	libraryEventMu      sync.Mutex
	libraryEventPending bool
	libraryEventRunning bool
	mu                  sync.Mutex
	presentationMu      sync.Mutex
	librarySaveMu       sync.Mutex
	shuttingDown        bool
	workClosing         bool
	workProducers       int
	settlements         browserSettlementOwners
	workChanged         chan struct{}
	workContext         context.Context
	workCancel          context.CancelFunc
	attached            bool
	url                 string
	title               string
	reason              string
	targetID            string
	generation          uint64
	loading             bool
	canGoBack           bool
	canGoForward        bool
	stateError          string
	surfaceVisible      bool
	observation         seam.BrowserObservation
	lastNavigation      *seam.BrowserNavigationReceipt
	lastNavigationTab   *browserTabState // the tab lastNavigation acted on
	lastKeyboard        *bridge.BrowserKeyboardShortcut
	chrome              browserChromeState // downloads and find (browserchrome.go)
	pageAccess          pageAccessState    // page permission prompts and popups (browserpageaccess.go)
	sourceProgress      *seam.BrowserSourceProgress
	configRevision      func() seam.ConfigRevision
	homepage            func() (string, seam.ConfigRevision)
	searchPrefix        func() string // the configured search engine URL prefix (browser_context_tab.go)
	toolbarOrigin       tools.Origin
	favicons            faviconQueue                                     // bounded tab-owned metadata reads
	egress              *egress.Guard                                    // agent destination policy (browseregress.go)
	agentTools          func(context.Context, string) (*[]string, error) // an agent role's tool list
	tabs                map[cef.Handle]*browserTabState
	tabOrder            []cef.Handle
	activeHandle        cef.Handle
	activeTabID         string
	tabCloses           map[cef.Handle]*tabCloseRequest // tabs whose page was asked to close (browsertab_close.go)
	closedTabs          []browserTabState
	historyStatus       seam.BrowserHistoryStatus
	history             []seam.BrowserHistoryEntry
	bookmarks           []seam.BrowserBookmark
	answers             []seam.BrowserAnswerReference
	closedAnswers       map[string]struct{}
	libraryStore        *browserlibrary.Store
	stageRect           cef.Rect
	rendererRect        cef.Rect
	rendererRectSource  string
	stageZoom           float64
	stageVisible        bool
	stageShownOnce      bool
	stageOcclusions     []cef.OcclusionRect
	nativeVisible       map[cef.Handle]bool // last native readback per handle (browservisibility.go)
	pageKeyboardAt      time.Time           // last host request to give a page the keyboard (browser_keyboard_return.go)

	// agentTabID is the tab the agent's last action was resolved to act in
	// (browserprivate.go, beginBrowserAgentAction). Only a click or key in that
	// tab is a takeover; one in any other tab is the person reading their own
	// (browser_page_input.go). Guarded by mu.
	agentTabID string

	privateAgentsDefault    func() (bool, seam.ConfigRevision)
	privatePopupsBlocked    func() bool
	privatePopupConfig      seam.ConfigControl
	privateAccessRevision   uint64 // b.mu
	privateAccessChangedTab string // b.mu
}

func newBrowserWiring(gate Gate, sh *shell.Shell, log *slog.Logger) *browserWiring {
	return &browserWiring{gate: gate, sh: sh, log: log, observationChanged: make(chan struct{})}
}

func (b *browserWiring) SetRouter(r *bridge.Router) { b.router = r }

// SetFocusAddress supplies the shell-owned native focus handoff. It is wired
// once before Start; keyboard receipts are only forwarded after the callback
// confirms focus on the shell STA.
func (b *browserWiring) SetFocusAddress(fn func(context.Context) error) {
	b.focusAddress = fn
}

// Start brings the browser capability up: CEF child, native read bridge, family
// registration, fan-out. On an engine-missing gate it posts the honest
// detached state and registers NOTHING -- the model is not offered a tool
// that cannot run, and chat/tools keep working (sibling liveness).
// fanout is the single consumer of the CEF host event stream; see the file
// comment for the multiplexing contract.
func (b *browserWiring) fanout(ctx context.Context, host *cef.Host) {
	for {
		dialogs, dialogChanged := host.ObserveJSDialogs()
		b.reconcileNativeJSDialogs(dialogs)
		select {
		case <-dialogChanged:
		case <-ctx.Done():
			return
		case ev, ok := <-host.Events():
			if !ok {
				return
			}
			if ctx.Err() != nil {
				return
			}
			if ev.Kind == cef.EventJSDialog || ev.Kind == cef.EventJSDialogReset {
				continue
			}
			if shellHandle, hasShell := b.sh.CEFShellHandle(); hasShell && ev.Handle == shellHandle {
				if ev.Kind == cef.EventKeyboard {
					b.logShellKeyboard(ev)
				}
				continue
			}
			if ev.Kind == cef.EventRenderGone {
				b.webmcp.RendererGone(int32(ev.Handle))
			}
			b.invalidateReadSnapshots(ev)
			b.routeEvent(ev)
		}
	}
}

func (b *browserWiring) logNativeOcclusion(handle cef.Handle, tabID, phase string, requested int, applyErr error, rb *cef.WindowReadback) {
	if rb == nil {
		return
	}
	args := []any{"module", string(seam.ModuleBrowser), "receipt", true, "phase", phase,
		"handle", handle, "tab_id", tabID, "requested_occlusions", requested,
		"actual_region_type", rb.RegionType}
	if applyErr != nil {
		args = append(args, "apply_error", applyErr.Error())
	}
	b.log.Info("browser occlusion readback", args...)
}
