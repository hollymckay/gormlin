package main

// headless_pool.go covers browser pool ownership.

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

// headlessMaxBrowsers bounds simultaneous invisible browsers: each is a
// renderer process, and a wide DAG fan-out must not exhaust memory.
const headlessMaxBrowsers = 8

// headlessBlankPage is where every native page is created, so no document but this one loads before the page's WebAuthn hook is attached.
const headlessBlankPage = "about:blank"

// headlessSiblingNavigateTimeout bounds the dispatch of a sibling's first navigation, not its load.
const headlessSiblingNavigateTimeout = 5 * time.Second

// usesHeadlessBrowser is the visible-profile authority rule. Spawned children
// and DAG workers are admitted as child work origins and browse headless;
// interactive and MCP calls, root runs and wakes have no child origin and use
// the operator's visible browser.
func usesHeadlessBrowser(execution tools.ExecutionContext) bool {
	return execution.AcceptedOrigin != nil && execution.AcceptedOrigin.Work != nil &&
		execution.AcceptedOrigin.Work.OriginKind == "child"
}

// headlessBrowsers leases one invisible browser to each owner, an agent
// operation or a stdio client's session, and closes it when the owner ends.
type headlessBrowsers struct {
	wiring  *browserWiring
	objects *objects.Store
	log     *slog.Logger
	// open, sibling and page are the native effects; a test replaces them because cef.Host runs only against a started CEF library.
	open    func(ctx context.Context, url string) headlessCreation
	sibling func(ctx context.Context, parent headlessCreation, url string) headlessCreation
	page    func(creation headlessCreation, opened cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage
	// cookies is a created page's own cookie bridge, used only for a lease bound to a profile.
	cookies func(creation headlessCreation) (headlessCookieBridge, bool)
	// passkeys is a created page's own authenticator bridge, attached to every lease's first page.
	passkeys func(creation headlessCreation) (headlessPasskeyAttach, bool)
	// webauthn is a created page's own WebAuthn hook opener and webAuthnHelper the helper its hook asks; every published page gets the hook.
	webauthn       func(creation headlessCreation) (headlessWebAuthnOpen, bool)
	webAuthnHelper func() cef.WebAuthnHelper
	// navigate loads a sibling's requested URL after its hook is attached; it checks no address, as the native creation it replaces checked none.
	navigate func(ctx context.Context, creation headlessCreation, opened cef.AgentCreationObservation, url string) error

	closedForRules map[seam.OpaqueID]bool
	mu             sync.Mutex
	leases         map[seam.OpaqueID]*headlessLease
	siblings       map[*headlessSibling]struct{} // charged with leases to the one headlessMaxBrowsers bound
	workers        int
	changed        chan struct{}
	// downloads is the one browser-MCP session's, nil where the store is not built.
	downloads browserMCPBook
}

// headlessCreation is the retained native creation a lease owns; *cef.AgentCreationTicket implements it.
type headlessCreation interface {
	Wait(context.Context) (cef.AgentCreationObservation, error)
	Observe() (cef.AgentCreationObservation, <-chan struct{})
	Dispatch() *cef.DispatchTicket
	Abandon()
	Retired() <-chan struct{}
}

// headlessPage is one created page's ports. retired closes when its event pump has returned.
type headlessPage struct {
	surface    *headlessSurface
	document   browsertools.DocumentReader
	navigation browsertools.Navigation
	newTab     browsertools.NewTab
	host       browsertools.BrowserHost
	dom        browsertools.DOM
	alive      func() error
	retired    <-chan struct{}
	handle     cef.Handle
	// metadata is the page's latest native address and title, never the requested URL.
	metadata func() cef.PageMetadata
}

// headlessMetadata is the creation's own native observation; *cef.AgentCreationTicket implements it.
type headlessMetadata interface{ PageMetadata() cef.PageMetadata }

// pageMetadata reads creation's latest native address and title; a creation
// that observes none reports none rather than an assumed value.
func pageMetadata(creation headlessCreation) func() cef.PageMetadata {
	if m, ok := creation.(headlessMetadata); ok {
		return m.PageMetadata
	}
	return func() cef.PageMetadata { return cef.PageMetadata{} }
}

type headlessLease struct {
	tabLife  context.Context
	endTabs  context.CancelFunc
	id       seam.OpaqueID // the owner this lease is charged to
	family   *browsertools.Family
	pump     <-chan struct{} // the published page's event pump; nil when no page was published
	creation headlessCreation
	ready    chan struct{}
	done     <-chan struct{}         // the owner's lifetime: the operation's end, or the client's disconnect
	released chan struct{}           // closed once native retirement has freed the reservation
	session  bool                    // a stdio client owns it, so each call's own lifetime is checked too
	profile  *browserMCPProfileClaim // the session's bound profile, restored before ready and exported before abandon; nil is memory only
	passkeys *headlessPasskeyKeeper  // the first page's authenticator, attached before ready and retired before abandon; protected by headlessBrowsers.mu
	webauthn headlessWebAuthnSlot    // attached before ready and closed before abandon
	abandon  sync.Once
	err      error
	agent    string // whose site rules the browser follows
	closing  bool   // protected, like family/pump/err, by headlessBrowsers.mu
}

// owner names the lease's owner in a refusal or a receipt.
func (l *headlessLease) owner() string {
	if l.session {
		return "session"
	}
	return "operation"
}

// ended is the refusal for a lease whose owner's lifetime is over.
func (l *headlessLease) ended() error {
	if l.session {
		return errors.New("headless browser: the client has disconnected, so its browser session is closed")
	}
	return errors.New("headless browser: the owning operation has ended")
}

// live is the lifetime check a mutation's admission and the native input guard
// share: the owner is live and, for a session, so is the calling operation.
func (l *headlessLease) live(ctx context.Context) error {
	select {
	case <-l.done:
		return l.ended()
	default:
	}
	if !l.session {
		return nil
	}
	call := tools.ExecutionContextFrom(ctx).OperationDone
	if call == nil {
		return errors.New("headless browser: the call carries no operation lifetime")
	}
	select {
	case <-call:
		return errors.New("headless browser: the calling operation has ended")
	default:
		return nil
	}
}

type headlessSiblingOpen func(context.Context, headlessCreation, string) headlessCreation

// Only publishSibling may load the requested document, after its hook is attached.
func blankSibling(open headlessSiblingOpen) headlessSiblingOpen {
	return func(ctx context.Context, parent headlessCreation, _ string) headlessCreation {
		return open(ctx, parent, headlessBlankPage)
	}
}

func newHeadlessBrowsers(host *cef.Host, wiring *browserWiring, store *objects.Store, log *slog.Logger) *headlessBrowsers {
	p := &headlessBrowsers{wiring: wiring, objects: store, log: log, leases: map[seam.OpaqueID]*headlessLease{},
		closedForRules: map[seam.OpaqueID]bool{}, siblings: map[*headlessSibling]struct{}{}, changed: make(chan struct{}), cookies: headlessCookies,
		passkeys: headlessPasskeyBridge, webauthn: headlessWebAuthnOpener, webAuthnHelper: headlessWebAuthnHelper}
	if newBrowserMCPBook != nil {
		p.downloads = newBrowserMCPBook()
	}
	p.open = func(ctx context.Context, url string) headlessCreation { return host.OpenAgentBrowserTicket(ctx, url) }
	p.sibling = blankSibling(func(ctx context.Context, parent headlessCreation, url string) headlessCreation {
		opened, _ := parent.Observe()
		return host.OpenAgentSiblingTicket(ctx, opened.Session, url)
	})
	p.navigate = func(ctx context.Context, _ headlessCreation, opened cef.AgentCreationObservation, url string) error {
		if opened.Session == nil {
			return errors.New("headless browser: the sibling page has no native session")
		}
		return opened.Session.Navigate(ctx, url)
	}
	p.page = func(creation headlessCreation, opened cef.AgentCreationObservation, owner seam.OpaqueID) headlessPage {
		surface := newHeadlessSurface(opened.Session, owner, log, p.readSnapshots())
		return headlessPage{surface: surface, document: surface.pageDocument, navigation: wiring.headlessNavigation(surface), newTab: surface.newTab, host: surface,
			dom: headlessDOM{surface: surface}, alive: surface.alive, retired: surface.retired, handle: opened.Session.Handle(),
			metadata: pageMetadata(creation)}
	}
	return p
}

// chargedLocked is every opening, open or retiring page: first pages and siblings share one bound; p.mu is held.
func (p *headlessBrowsers) chargedLocked() int { return len(p.leases) + len(p.siblings) }
