package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/bridge"
	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/heartbeat"
	"github.com/jeffpierce/gormlin/internal/hostprocess"
	"github.com/jeffpierce/gormlin/internal/providerhost"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/tools/actionlog"
	computertools "github.com/jeffpierce/gormlin/internal/tools/computeruse"
)

const windowCloseTimeout = 5 * time.Second

// The native shell renders before provider startup. One automatic owner retries
// unfinished stages while the same page handler retains valid early requests.
func runWindow(ctx context.Context, d windowDeps, exitAfterSeconds int) (reason string, err error) {
	quitContext := ctx
	handBootQuitToWindow(quitContext) // a quit signal from here on waits for runWindowLifetime (boot_signal.go)
	log := d.log
	if log == nil {
		log = slog.Default()
	}
	d.log = log
	// The assets and the native window were started by boot beside the store
	// stages (window_prelude.go). Until this function joins the prelude, an early
	// failure must still release the window it may have created.
	prelude := d.prelude
	if prelude == nil {
		return "", preSurfaceFailure("window-assets", errors.New("window prelude was not started by boot"))
	}
	ctx, cancel := prelude.ctx, prelude.cancel
	defer cancel(nil)
	adopted := false
	defer func() {
		if !adopted {
			err = errors.Join(err, prelude.abandon())
		}
	}()

	commandJobs, err := buildCommandJobs(ctx, d.homes, d.cfg.DataRoot, log)
	if err != nil {
		return "", preSurfaceFailure("window-jobs", err)
	}
	defer timedTeardown(log, "command-jobs", func() { err = errors.Join(err, closeCommandJobs(commandJobs, log)) })
	jobFiles, err := newJobLifecycle(d.homes, commandJobs, log)
	if err != nil {
		return "", preSurfaceFailure("window-jobs", err)
	}
	var w *windowStartup
	readProjectBoundary := func(ctx context.Context, root string, agent seam.OpaqueID) (*seam.ProjectReadBoundary, error) {
		return w.readExecProjectBoundary(ctx, root, agent)
	}
	registry, _, workspaceRoot, err := buildToolRegistry(ctx, d.cfg, string(d.standing.ConversationID), commandJobs, jobFiles, d.configAuthority, log, readProjectBoundary)
	if err != nil {
		return "", preSurfaceFailure("window-tools", err)
	}
	registry.MustMountFamily(tools.IntrospectFamily, tools.Member{Rename: map[string]string{"list": "recent_actions", "detail": "recent_action_detail"}, Def: actionlog.Definition(), Handler: actionlog.Handler()})
	computer, err := newComputerUse(d.cfg.DataRoot, d.homes.Settings, log)
	if err != nil {
		return "", preSurfaceFailure("window-computer-use", err)
	}
	computer.SetHolders(computerUseHolders(d.configAuthority))
	defer timedTeardown(log, "computer-use", func() { err = errors.Join(err, computer.Close()) })
	d.workspaceRoot, d.workspaceSource = workspaceRoot.Path, workspaceRoot.Source
	store := d.store
	if store == nil {
		return "", preSurfaceFailure("window-conversation", errors.New("boot transcript authority is not initialized"))
	}
	if err := registerChildJobs(jobFiles, store); err != nil {
		return "", preSurfaceFailure("window-jobs", err)
	}
	store.SetStandingAgentAuthority(d.configAuthority)
	store.SetWorkBindingValidator(d.configAuthority.ValidateWorkBinding)
	store.SetWorkDispatchValidator(d.configAuthority.ValidateWorkDispatch)
	store.SetWorkRouteModelValidators(d.configAuthority.ValidateWorkRouteModel, d.configAuthority.ValidateWorkRouteModelDispatch)
	store.SetHostProcessObserver(hostprocess.Observe)
	store.SetCommandJobActivityReader(commandJobs)
	commandJobs.Sources = store
	if d.bootStores == nil {
		if err := configureWindowUsage(store, d.usage); err != nil {
			return "", preSurfaceFailure("window-usage", err)
		}
	}
	surface, err := openConversationSurface(ctx, store, d.cfg.SessionMode)
	if err != nil {
		return "", preSurfaceFailure("window-conversation", err)
	}
	store.SetCurrentEndpoint(surface.Endpoint)
	d.store = store
	registerIntrospectThinking(registry, store, d.diagnostics)
	surfaceEndpoint := surface.Endpoint
	defer timedTeardown(log, "conversation-surface", func() { closeConversationSurface(store, surfaceEndpoint) })
	d.standing = seam.Conversation{ConversationID: surface.Conversation.ConversationID,
		StandingAgentID: surface.Conversation.StandingAgentID, HeadID: surface.Conversation.HeadID,
		Generation: surface.Conversation.Generation}
	objects, err := openImageObjects(d.cfg.DataRoot) // the same folder the prelude gave the shell
	if err != nil {
		return "", preSurfaceFailure("window-objects", err)
	}
	computertools.Register(registry, computer, objects, computerUseHolders(d.configAuthority))

	startup, err := providerhost.NewStartupSession(d.configAuthority, nil, surface.Endpoint, log)
	if err != nil {
		return "", err
	}
	defer timedTeardown(log, "startup-session", func() { _ = startup.Close() })
	lanes := bridge.NewLanes(log)
	// Join the prelude: the assets and the native window were started by boot
	// beside the store stages (window_prelude.go), and are normally ready by now.
	// Ownership and teardown of the window are the same as when it was created here.
	prelude.join()
	adopted = true
	sh := prelude.sh
	if sh != nil {
		defer func() { err = errors.Join(err, retainWindowNativeOwner(sh, log)) }()
	}
	if prelude.err != nil {
		closeCtx, stop := context.WithTimeout(context.Background(), windowCloseTimeout)
		defer stop()
		_ = lanes.Close(closeCtx)
		return "", preSurfaceFailure(prelude.failStage, prelude.err)
	}
	host, shellHandle := prelude.host, prelude.shellHandle
	harnessSecure := &harnessSecureProbe{}
	registerHarnessScreenshot(registry, host, shellHandle, objects, harnessSecure, log)
	w = &windowStartup{publishedCh: make(chan struct{}), ctx: ctx, cancel: cancel, d: d, startup: startup, computer: computer,
		harnessSecure: harnessSecure, heartbeatStore: heartbeat.NewStore(d.homes, log),
		jobs: commandJobs, jobFiles: jobFiles, registry: registry, store: store,
		surface: surface, objects: objects, lanes: lanes, sh: sh, log: log}
	if err := w.prepareStartupDAG(); err != nil {
		cancel(err)
		recordWindowStartupFailure(log, "dag-control-owner", err)
		closeCtx, stop := context.WithTimeout(context.Background(), windowCloseTimeout)
		defer stop()
		return "", errors.Join(fmt.Errorf("window: prepare retained DAG control: %w", err), lanes.Close(closeCtx))
	}
	w.dagStore.SetCommandJobActivityReader(commandJobs)
	chat := w.prepareChatReadiness()
	if d.flags.remoteListen != "" {
		w.remote = startEarlyRemoteView(w, d.flags.remoteListen)
	}
	w.workers.Add(1)
	go func() { defer w.workers.Done(); w.watchShellChannelRetirement(host) }()
	defer timedTeardown(log, "provider-host", func() { err = errors.Join(err, closeHostProviders(w.providers, log)) },
		func() []any { return w.providers.ShutdownProgress() })
	w.gate = bridge.AttachStartup(sh, bridge.StartupDeps{
		Chat:          &chat,
		CommandJobs:   w.jobs,
		StartupDAG:    w.startupDAGOwner,
		ComputerUse:   computer,
		Endpoint:      &w.surface.Endpoint,
		ProviderAdmin: w, HostDiagnostics: d.diagnostics,
		WindowControl: windowControlHandler(sh), ShellFocusObservation: shellFocusObservation(sh),
		ShellFocusDebugEnabled: shellFocusDebugEnabled(d.configAuthority), Lanes: lanes, Log: log,
		StartupRecoveryStop: w.startupRecoveryStopOwner,
	})
	sh.OnNavigationCompleted(func(string) { go w.repost() })
	recovery := newShellRecovery(log, sh.NavigateCEFShellURL, func() bool {
		if ctx.Err() != nil {
			return true
		}
		select {
		case <-sh.Done():
			return true
		case <-host.WindowClosed():
			return true
		default:
			return false
		}
	})
	w.recovery = recovery
	stopShellObservation, err := observeCEFShell(host, shellHandle, sh, log, recovery,
		func(ev cef.Event) { w.routeShellContextMenu(host, shellHandle, ev) })
	if err != nil {
		recordWindowStartupFailure(log, "window-shell-observation", err)
		return "", errors.Join(fmt.Errorf("window: observe CEF shell: %w", err), w.shutdown())
	}
	defer timedTeardown(log, "shell-observation", stopShellObservation)
	// The renderer can activate after normal composition has produced the first
	// host/browser states. Replay those replaceable states before posting the
	// current snapshot; the shell channel never treats an unready post as sent.
	stopShellActivation, err := host.ObserveShellActivation(shellHandle, func() {
		if ctx.Err() != nil {
			return
		}
		recovery.Activated()
		if replayErr := sh.FlushCEFPageState(); replayErr != nil {
			if !errors.Is(replayErr, io.ErrClosedPipe) {
				log.Error("shell state replay failed", "effect", "window_page_may_show_stale_state", "module", "shell", "receipt", true,
					"cause_type", fmt.Sprintf("%T", replayErr), "cause", replayErr.Error())
			}
		}
	})
	if err != nil {
		recordWindowStartupFailure(log, "window-shell-activation", err)
		return "", errors.Join(fmt.Errorf("window: observe CEF shell activation: %w", err), w.shutdown())
	}
	defer timedTeardown(log, "shell-activation", stopShellActivation)
	if err := sh.NavigateCEFShell(); err != nil {
		recordWindowStartupFailure(log, "window-shell-navigation", err)
		return "", errors.Join(fmt.Errorf("window: navigate CEF shell: %w", err), w.shutdown())
	}
	// The normal shell, Admin, and chat controls
	// remain usable when a saved provider cannot start. A message on that route
	// reports its real error. Finalization loads launch configuration, composes
	// the normal owners, marks startup ready, publishes the router, and posts the
	// normal state.
	if err := w.registerDiagnostics(); err != nil {
		recordWindowStartupFailure(log, "window-diagnostics", err)
		return "", errors.Join(err, w.shutdown())
	}
	w.repost()
	// Providers open only once the login environment capture has had its bounded wait (boot_environment_wait.go).
	w.startAutomaticStartupAfterEnvironment()
	if d.bootStores == nil {
		w.startRecoveryObservers()
	}
	w.startGoalCheckIns()
	return w.runWindowLifetime(quitContext, host, exitAfterSeconds, recovery.Lost(), d.activation.restart)
}

// ## Amendment record (2026-09-24)
// - Replaced cmd/gormlin/window.go:165-167:
//   // The normal shell, Admin, and chat controls remain usable when a saved
//   // provider cannot start. A message on that route reports its real error;
//   // key reentry is available from the normal account controls.
