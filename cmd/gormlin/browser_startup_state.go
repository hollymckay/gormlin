package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	browserlibrary "github.com/jeffpierce/gormlin/internal/browser/library"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// The browser wiring owns this cursor for its lifetime. Waiting, cancellation,
// Retry and Stay never replace completed registrations or the event consumer.
type browserStartupState struct {
	mu                 sync.Mutex
	next               int
	stage              string
	attempt            uint64
	err                error
	saved              browserlibrary.Snapshot
	historyLoadStarted time.Time
	host               *cef.Host
	handle             cef.Handle
	key                cef.BrowserKey
	navigation         *cef.DispatchTicket
	installCloseSafe   func()
	// initialDeferred: the initial tab's saved page waits for its selection
	// (browser_restore_defer.go). Set once by attachStartupBrowser, never
	// recomputed: the tab row it was read from can change afterwards.
	initialDeferred bool

	// Phase B (restore_tabs, initial_navigation, ready) waits for the chat's first paint.
	// paint is set once, before the composition publishes, and never changes after.
	paint      *browserPaintGate
	phaseBHeld bool        // StartAttempt returned before restore_tabs; runDeferredStartup finishes the cursor
	args       startupArgs // what phase B needs from StartAttempt's caller
	onReady    func()      // runs once phase B completes
}

type startupArgs struct {
	reg                            *tools.Registry
	dataRoot, standingID, homepage string
}

type startupStep struct {
	name   string
	phaseB bool
	run    func() error
}

func (b *browserWiring) Start(ctx context.Context, reg *tools.Registry, dataRoot, standingID, homepage string) error {
	return b.StartAttempt(ctx, ctx, reg, dataRoot, standingID, homepage)
}

func (b *browserWiring) StartAttempt(ctx, lifetime context.Context, reg *tools.Registry, dataRoot, standingID, homepage string) error {
	state := &b.startupState
	state.mu.Lock()
	defer state.mu.Unlock()
	if b.gate.EngineMissing {
		b.mu.Lock()
		b.reason = ErrCodeBrowserEngineMissing + ": " + b.gate.Reason
		b.mu.Unlock()
		b.log.Warn("browser wiring degraded", "effect", "browser_unavailable_until_engine_is_present", "module", string(seam.ModuleBrowser), "receipt", true,
			"stage", "browser-wiring", "engine_missing", true, "reason", b.gate.Reason)
		b.postState()
		return nil
	}
	args := startupArgs{reg, dataRoot, standingID, homepage}
	// Restore and navigation belong to the deferred owner even if the desktop
	// has already painted while the normal services were composing.
	hold := state.paint != nil
	return b.runStartupSteps(ctx, lifetime, b.startupSteps(ctx, lifetime, args), hold, args)
}

// startupSteps is the browser's startup cursor in order. The last three steps are phase B:
// they restore saved tabs and navigate, which compete with the chat's first paint, so
// StartAttempt stops before them and runDeferredStartup runs them once the chat has painted.
func (b *browserWiring) startupSteps(ctx, lifetime context.Context, a startupArgs) []startupStep {
	state := &b.startupState
	reg, dataRoot, standingID, homepage := a.reg, a.dataRoot, a.standingID, a.homepage
	return []startupStep{
		{"library", false, func() error { return b.loadStartupLibrary(ctx) }},
		{"attachment", false, func() error { return b.attachStartupBrowser(lifetime) }},
		{"page_rules", false, func() error { return b.startPageRuleMirror(lifetime, state.host) }},
		{"ownership", false, func() error { return b.startOwnership(lifetime) }},
		{"viewport", false, func() error {
			if err := b.ensureRendererViewport(ctx, state.handle, false); err != nil {
				b.log.Warn("browser initial renderer viewport unavailable", "effect", "page_view_size_set_on_next_stage_or_mutation", "module", "browser", "cause", err, "retry", "stage_or_mutation")
			}
			return nil
		}},
		{"webmcp", false, func() error { return b.startWebMCP(lifetime, reg, state.host) }},
		{"tools", false, func() error { return b.registerStartupBrowserTools(reg, dataRoot, standingID) }},
		{"close_safe_route", false, func() error {
			if state.installCloseSafe != nil {
				state.installCloseSafe()
			}
			return nil
		}},
		{"observers", false, func() error {
			fanoutCtx, cancel := context.WithCancel(lifetime)
			b.stopFanout = cancel
			b.fanoutDone = make(chan struct{})
			var observers sync.WaitGroup
			observers.Add(2)
			go func() { defer observers.Done(); b.fanout(fanoutCtx, state.host) }()
			go func() { defer observers.Done(); b.watchQuitCancelled(fanoutCtx, state.host) }()
			go func() { observers.Wait(); close(b.fanoutDone) }()
			b.startSecureBrowsing(state.host, dataRoot)
			return nil
		}},
		{"restore_tabs", true, func() error {
			var remaining []seam.BrowserTab
			if len(state.saved.Tabs) > 0 {
				remaining = state.saved.Tabs[1:]
			}
			return b.restoreSavedTabs(ctx, state.host, remaining, state.saved.ActiveID)
		}},
		{"initial_navigation", true, func() error { return b.navigateStartupBrowser(ctx, homepage) }},
		{"ready", true, func() error { return b.finishStartupBrowser(ctx, lifetime) }},
	}
}

// runStartupSteps advances the persistent cursor; the caller holds state.mu. With hold set it stops
// before the first phase B step and leaves the cursor there for runDeferredStartup.
func (b *browserWiring) runStartupSteps(ctx, lifetime context.Context, steps []startupStep, hold bool, args startupArgs) error {
	state := &b.startupState
	state.attempt++
	for state.next < len(steps) {
		step := steps[state.next]
		state.stage = step.name
		if hold && step.phaseB {
			state.phaseBHeld, state.args = true, args
			b.log.Info("browser startup deferred until chat first paint", "module", "browser", "next_stage", step.name,
				"effect", "saved tabs are restored and the first page navigates after the chat has painted")
			return nil
		}
		err := ctx.Err()
		if err == nil {
			err = lifetime.Err()
		}
		if err == nil {
			err = step.run()
		}
		if err != nil {
			state.err = fmt.Errorf("browser startup %s: %w", step.name, err)
			reason := "The Browser could not finish " + browserStartupDescription(step.name) + ". Retrying automatically."
			var failure *browserStartFailure
			if errors.As(err, &failure) {
				reason = failure.reason
			}
			if errors.Is(err, context.Canceled) {
				reason = "Browser startup is paused. Its current work is retained for retry."
			}
			b.log.Warn("browser startup retained", "module", "browser", "receipt", true,
				"stage", step.name, "attempt", state.attempt, "cause", err, "shown", reason,
				"effect", "same_browser_owners_retained_for_retry_or_shutdown")
			return b.startFailed(reason, state.err)
		}
		state.next++
		state.err = nil
	}
	return nil
}

func browserStartupDescription(stage string) string {
	switch stage {
	case "library":
		return "reading saved tabs and bookmarks"
	case "attachment":
		return "attaching its page surface"
	case "ownership":
		return "setting up input ownership"
	case "page_rules":
		return "applying saved page permissions"
	case "viewport":
		return "setting up page geometry"
	case "webmcp":
		return "setting up page tools"
	case "tools":
		return "registering browser tools"
	case "close_safe_route":
		return "connecting close and dialog controls"
	case "observers":
		return "starting page observation"
	case "restore_tabs":
		return "restoring saved tabs"
	case "initial_navigation":
		return "opening its first page"
	default:
		return "startup"
	}
}

func (b *browserWiring) startupStage() string {
	b.startupState.mu.Lock()
	defer b.startupState.mu.Unlock()
	return b.startupState.stage
}
