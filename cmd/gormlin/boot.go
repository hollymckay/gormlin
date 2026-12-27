package main

// boot.go covers startup sequence.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/diaghost"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// bootWithProfile runs the startup route in order, emitting a receipt=true line after
// every stage: diag sinks -> config seed -> homes open -> config authority ->
// {stores (jobs settle, usage, transcripts + standing main), window prelude,
// login environment} run together -> window (runWindow: message authority,
// lanes, shell, bridge, host.ready) -> run -> orderly reverse shutdown.
// --dump-transcript and --no-window take the headless path instead, where
// the message authority is not constructed; --browser-mcp also takes no
// single-instance claim and runs on its own root (headless_root.go), removed
// after a confirmed shutdown, and on Linux owns its process's session bus
// address and descendants (browser_mcp_process_linux.go). Any failure exits non-zero with
// the typed cause named on stderr through the diag sinks; nothing is
// swallowed.
func bootWithProfile(flags cliFlags, stdout, stderr io.Writer, gate Gate, gateErr error, selectProfile func(context.Context, cliFlags, *slog.Logger) (cliFlags, bootProfile, string, error)) int {
	bootStarted := time.Now().UTC()
	bootClock.mark("boot-entry") // main() to here: flag parsing, console, CEF gate
	var openedHomes *homes.Homes
	ctx, stop, quitReceipt := notifyBootQuit(withBootWindowLifetime(platformBootContext(), !flags.noWindow && !flags.dumpTranscript))
	defer stop()

	stderrSink, ring, sessionID, ringHandler, earlyLog, early := earlyBootLog(flags, stderr)
	flags, profile, stage, err := selectProfile(ctx, flags, early)
	if err != nil {
		return failBoot(ctx, early, stage, err, nil, nil, stderrSink, flags)
	}
	bootClock.mark("profile-prep")
	defer func() {
		if mayReleaseProfile(openedHomes) {
			_ = profile.instance.Close()
		}
	}()
	cfg, sources, private, textRoot, stage, err := seedBootRoots(flags, profile, early)
	if textRoot != nil {
		defer textRoot.Close()
	}
	if err != nil {
		if private == nil {
			return failBoot(ctx, early, stage, err, nil, nil, stderrSink, flags)
		}
		return failBoot(ctx, early, stage, err, nil, nil, stderrSink, flags, private.releaser(early))
	}
	var bound *browserMCPProfileBinding
	if private != nil {
		if flags.browserMCPProfile != "" {
			if bound, err = browserMCPServiceProfile(flags.browserMCPProfile, textRoot); err != nil {
				return failBoot(ctx, early, "browser-mcp-profile", err, nil, nil, stderrSink, flags, private.releaser(early))
			}
		}
		flags.dataRoot, flags.dataRootFromProfile, profile.root = private.path, false, private.path
		if cfg, sources, err = resolveBootConfig(flags, profile, early); err != nil {
			return failBoot(ctx, early, "config-seed", err, nil, nil, stderrSink, flags, private.releaser(early))
		}
	}
	releaseRoot := private.releaser(early) // after every writer of the root: the closers run once the file log closes
	launchRoot := cfg.DataRoot
	flags.bootDataRoot = launchRoot
	if flags.dumpTranscript {
		if err := dumpBootTranscript(ctx, stdout, launchRoot, early); err != nil {
			return failBoot(ctx, early, "dump-transcript", err, nil, nil, stderrSink, flags)
		}
		_ = stderrSink.CloseWithin(stderrFlushTimeout)
		return exitOK
	}
	instance, forwarded, err := claimPreparedInstance(ctx, flags, profile, launchRoot, early)
	if err != nil {
		reportProfileAdoption(early, profile)
		return failBoot(ctx, early, "single-instance", err, nil, nil, stderrSink, flags, releaseRoot)
	}
	bootClock.mark("single-instance-claim") // includes waiting for a restarted owner to release the profile
	defer func() {
		if mayReleaseProfile(openedHomes) {
			_ = instance.Close()
		}
	}()
	if forwarded {
		reportProfileAdoption(early, profile)
		fmt.Fprintf(stdout, "gormlin: launch acknowledged by the running host (root %s)\n", instance.Names().Key)
		_ = stderrSink.CloseWithin(stderrFlushTimeout)
		return exitOK
	}
	if instance.Primary() {
		if err := instance.PrepareRoot(launchRoot); err != nil {
			return failBoot(ctx, early, "single-instance", err, nil, nil, stderrSink, flags)
		}
	}
	bootClock.mark("prepare-root")
	logsDir := filepath.Join(launchRoot, "logs")
	logPath := filepath.Join(logsDir, logFileName)
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return failBoot(ctx, early, "diag-sinks", err, nil, nil, stderrSink, flags, releaseRoot)
	}
	initialFileSink, err := diag.NewRetainedFileSink(logPath, "json", diag.DefaultLogFileMaxBytes,
		diag.MaxLogRetentionBudgetBytes, diag.MaxLogRetentionAge) // the saved budget and age apply at config-authority (logging_config.go)
	if err != nil {
		return failBoot(ctx, early, "diag-sinks", err, nil, nil, stderrSink, flags, releaseRoot)
	}
	fileSink := diag.NewFileSinkSlot(initialFileSink, "json", logPath)
	handler := diag.New(stderrSink, fileSink.Handler(), ringHandler)
	applyLaunchLevel(handler, flags)
	handler.HoldBelowFloor(diag.DefaultBootHoldLimit) // until the configured level is read (boot_hold.go)
	handler.SetModules(flags.debugModules)
	log := slog.New(handler).With("session_id", sessionID)
	releaseRoot = private.releaser(log)
	replayEarlyLog(log, earlyLog, fileSink.Handler())
	quitReceipt(log) // into the file log: a signal that came earlier is buffered until here
	diagnostics := diaghost.New(ring, sessionID, logPath)
	publishLoggingState(fileSink, diagnostics, 0, diag.DefaultLogRetentionBudgetBytes)
	// Transcript logging uses slog.Default.
	slog.SetDefault(log)
	installProcessObserver(log)
	bootClock.mark("sink-open")
	bootClock.attach(log)
	crashReported := logSinkReceipts(log, flags, profile, cfg.DataRoot, sources, instance, logsDir, sessionID)
	previousExit := bootPreviousExit(log, logsDir, logPath, previousSessionCutoff(bootStarted, instance), sessionID, instance.Primary() && !flags.noWindow, crashReported)
	prevDiag := &previousDiagnostics{log: log, ring: ring, fileSink: fileSink, bootStarted: bootStarted, instance: instance,
		sessionID: sessionID, owner: instance.Primary() && !flags.noWindow, crashReported: crashReported}

	// Stage: cef-gate. The gate itself already ran as main()'s FIRST
	// statement; this is its durable receipt, plus the typed
	// degradation cause when the engine is missing. Headless work may continue
	// without CEF; a windowed launch requires CEF because it owns the shell.
	log.Info("boot receipt", gate.Receipt()...)
	if gateErr != nil {
		log.Warn("cef gate degraded", "effect", "browser_unavailable_until_cef_is_present", "module", "cli", "receipt", true, "stage", "cef-gate",
			"error_type", fmt.Sprintf("%T", gateErr), "error", gateErr.Error())
	}

	// Reuse the captured seed; never resolve a different identity after claim.
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "config-seed", "fields", len(sources))

	// Stage: homes open. Transcripts, settings, the usage log and job
	// files live under the data root; nothing is read until used.
	l, err := homes.Open(cfg.DataRoot, log)
	if err != nil {
		return failBoot(ctx, log, "homes-open", err, nil, fileSink, stderrSink, flags, releaseRoot)
	}
	openedHomes = l
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "homes-open", "data_root", cfg.DataRoot)
	bootClock.mark("homes-open")

	authority, startConfig, stopConfig, err := openLiveConfig(ctx, l, cfg, flags, profile.options, log, handler, loggingConsumer{slot: fileSink, diagnostics: diagnostics})
	if err != nil {
		return failBoot(ctx, log, "config-authority", err, l, fileSink, stderrSink, flags, releaseRoot)
	}
	bootClock.mark("config-authority")
	defer stopConfig()
	// Stages: the stores run together (boot_parallel.go): the jobs index and
	// interrupted-work settle, the usage store, the transcript store with standing
	// main. Beside them run the window prelude (assets and the native window,
	// window_prelude.go) and the login-shell capture (boot_environment_wait.go).
	// Windowed startup takes the chat stores first. The full join belongs to the live owners.
	prelude := startBootWindowPrelude(ctx, flags, gate, authority, log)
	environment, lateEnvironment, environmentStarted := startBootEnvironment(ctx, log)
	storesCtx, cancelStores := context.WithCancel(ctx)
	defer cancelStores()
	stages := realBootStoreStages(storesCtx, l, authority, profile, instance.Primary() && !flags.noWindow, log)
	stores, handoff, drainStores, stageErr := bootStoresForLaunch(storesCtx, cancelStores, stages, flags.dumpTranscript || flags.noWindow, log)
	if stageErr != nil {
		if stageErr.stage == "standing-main" {
			stopConfig()
		}
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, stageErr.stage, stageErr.err, l, fileSink, stderrSink, flags, releaseRoot)
	}
	usageStore, transcripts, st := stores.usage, stores.transcripts, stores.standing
	if err := registerBootDiagnostics(diagnostics, sessionID, bootStarted, cfg, sources, gate, l, logsDir); err != nil {
		drainStores()
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, "diagnostic-wiring", err, l, fileSink, stderrSink, flags, releaseRoot)
	}
	if err := registerDurabilityDiagnostics(diagnostics, l, transcripts, authority); err != nil {
		drainStores()
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, "diagnostic-wiring", err, l, fileSink, stderrSink, flags, releaseRoot)
	}

	if flags.dumpTranscript || flags.noWindow {
		awaitBootEnvironment(environment, environmentStarted, "headless", log)
		prevDiag.start("headless") // no window to wait for
		runCtx, stopRun := withRunDeadline(ctx, flags.exitAfterSeconds)
		defer stopRun()
		closeOwner := releaseInstance(instance, log)
		var err error
		if private != nil { // the browser-MCP run: no providers, outbound MCP clients, Palace, tool face or listener
			browser, compose := browserMCPEngine(gate)
			err = runOwnedBrowserMCP(runCtx, browser, private.path, os.Stdin, stdout, log, withBrowserProfile(withBrowserTextRoot(compose, textRoot), bound), private.awaitConfirmation())
		} else {
			err = runHeadless(runCtx, flags, stdout, l, usageStore, authority, startConfig, st.ConversationID, instance, log)
		}
		stopConfig()
		if err != nil {
			if exitDeadlineExpired(runCtx, flags.exitAfterSeconds) && err == context.DeadlineExceeded {
				log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "run-complete", "reason", "exit-after-seconds")
				return shutdown(log, l, fileSink, stderrSink, closeOwner, releaseRoot)
			}
			return failBoot(ctx, log, "headless", err, l, fileSink, stderrSink, flags, closeOwner, releaseRoot)
		}
		return shutdown(log, l, fileSink, stderrSink, closeOwner, releaseRoot)
	}
	if gate.EngineMissing {
		cause := gateErr
		if cause == nil {
			cause = &ErrBrowserEngineMissing{Code: ErrCodeBrowserEngineMissing,
				ReleaseDir: gate.ReleaseDir, Reason: gate.Reason}
		}
		drainStores()
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, "cef-gate", cause, l, fileSink, stderrSink, flags)
	}

	// Bind the already-claimed instance to the window activation consumer.
	activation := newActivationRelay(ctx, log)
	closeActivation := openActivationRoute(activation, instance, launchRoot, flags.activationURI, flags.noActivationRegistration, log)
	defer func() {
		if mayReleaseProfile(openedHomes) {
			closeActivation()
		}
	}()
	registerDefaultBrowser(flags, launchRoot, log)

	// Stage: window. runWindow owns assets-materialize, the message
	// authority, bridge lanes, shell start, bridge attach, host.ready, the
	// run wait, and its own reverse teardown; boot.go keeps homes and diag
	// teardown. The standing coordinate converts to the seam shape exactly
	// the way conversation.Store.EnsureStandingMain does (store.go:96-105).
	snapshot := authority.Current()
	runCtx, stopRun := withRunDeadline(ctx, flags.exitAfterSeconds)
	defer stopRun()
	// Crash evidence follows the window: host-ready starts it (window_startup.go);
	// the timer is the backstop if composition never gets there.
	backstop := time.AfterFunc(afterReadyBackstop, func() { prevDiag.start("backstop") })
	defer backstop.Stop()
	bootClock.mark("window-handoff")
	reason, err := runWindow(runCtx, windowDeps{
		afterReady:         func() { prevDiag.start("host-ready") },
		instance:           instance,
		configAuthority:    authority,
		diagnostics:        diagnostics,
		environment:        environment,
		lateEnvironment:    lateEnvironment,
		prelude:            prelude,
		environmentStarted: environmentStarted,
		startConfig:        startConfig,
		flags:              flags,
		cfg:                snapshot.Config,
		rev:                snapshot,
		gate:               gate,
		homes:              l,
		usage:              usageStore,
		bootStores:         handoff,
		previousExit:       previousExit,
		store:              transcripts,
		standing: seam.Conversation{
			ConversationID:  seam.OpaqueID(st.ConversationID),
			HeadID:          seam.OpaqueID(st.HeadID),
			Generation:      int(st.Generation),
			StandingAgentID: seam.OpaqueID(st.StandingAgentID),
		},
		log:          log,
		activation:   activation,
		autorunStage: flags.autorunStage,
	}, flags.exitAfterSeconds)
	drainStores()
	timedTeardown(log, "config", stopConfig)
	if err != nil {
		// The request reason is separate from cleanup. A joined deadline error
		// must not hide another retained shutdown failure.
		stage := "window"
		var creation *windowPreSurfaceError
		if errors.As(err, &creation) {
			stage = creation.stage
		}
		return failBoot(ctx, log, stage, err, l, fileSink, stderrSink, flags, closeActivation)
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "run-complete", "reason", reason)
	return shutdown(log, l, fileSink, stderrSink, closeActivation)
}
