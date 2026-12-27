package main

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

const (
	logFileName = "gormlin.log.jsonl"
)

// boot runs the startup route in order, emitting a receipt=true line after
// every stage: diag sinks -> config seed -> homes open -> config authority ->
// {stores (jobs settle, usage, transcripts + standing main), window prelude,
// login environment} run together -> window (runWindow: message authority,
// lanes, shell, bridge, host.ready) -> run -> orderly reverse shutdown.
// --dump-transcript and --no-window take the headless path instead, where
// the message authority is not constructed. Any failure exits non-zero with
// the typed cause named on stderr through the diag sinks; nothing is
// swallowed.
func boot(flags cliFlags, stdout, stderr io.Writer, gate Gate, gateErr error) int {
	bootStarted := time.Now().UTC()
	bootClock.mark("boot-entry") // main() to here: flag parsing, console, CEF gate
	var openedHomes *homes.Homes
	ctx, stop, quitReceipt := notifyBootQuit(withBootWindowLifetime(platformBootContext(), !flags.noWindow && !flags.dumpTranscript))
	defer stop()

	// The stderr sink exists before anything that can fail, so an induced
	// failure (an unwritable data root, observation 9) still reports its
	// typed cause through a diag sink rather than a bare panic. It is
	// asynchronous and bounded (diag.AsyncSink): a parent that stops draining
	// the pipe costs dropped stderr lines, never a blocked goroutine — the
	// synchronous version froze the shell's STA thread on its first receipt
	// and hung the process.
	stderrSink := diag.NewAsyncSink(diag.NewStderrSink(stderr), diag.DefaultStderrQueueCapacity)
	ring := diag.NewRing()
	diag.Install(ring)
	sessionID := string(seam.NewOpaqueID())
	ringHandler := diag.NewRingHandler(ring)
	earlyLog := diag.NewEarlyBuffer(diag.DefaultEarlyBufferLimit) // into the file once it opens (boot_hold.go)
	earlyHandler := diag.New(stderrSink, ringHandler, earlyLog.Handler())
	applyLaunchLevel(earlyHandler, flags)
	early := slog.New(earlyHandler).With("session_id", sessionID)

	// Resolve the clicked notification's profile before any profile writes.
	var activationErr error
	flags, activationErr = notificationProfileFlags(flags, early)
	if activationErr != nil {
		return failBoot(ctx, early, linkProfileStage(activationErr), activationErr, nil, nil, stderrSink, flags)
	}
	// Resolve the effective bootstrap identity before opening writable state.
	if flags.dumpTranscript && flags.adoptProfileFrom != "" {
		return failBoot(ctx, early, "profile-adoption", errors.New("--dump-transcript cannot adopt a profile; run adoption separately"), nil, nil, stderrSink, flags)
	}
	profile, err := prepareBootProfile(ctx, flags, early)
	if err != nil {
		return failBoot(ctx, early, "profile-adoption", err, nil, nil, stderrSink, flags)
	}
	bootClock.mark("profile-prep")
	defer func() {
		if mayReleaseProfile(openedHomes) {
			_ = profile.instance.Close()
		}
	}()
	cfg, sources, err := resolveBootConfig(flags, profile, early)
	if err != nil {
		return failBoot(ctx, early, "config-seed", err, nil, nil, stderrSink, flags)
	}
	bootClock.mark("config-resolve")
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
		return failBoot(ctx, early, "single-instance", err, nil, nil, stderrSink, flags)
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
		return failBoot(ctx, early, "diag-sinks", err, nil, nil, stderrSink, flags)
	}
	initialFileSink, err := diag.NewRetainedFileSink(logPath, "json", diag.DefaultLogFileMaxBytes,
		diag.MaxLogRetentionBudgetBytes, diag.MaxLogRetentionAge) // the saved budget and age apply at config-authority (logging_config.go)
	if err != nil {
		return failBoot(ctx, early, "diag-sinks", err, nil, nil, stderrSink, flags)
	}
	fileSink := diag.NewFileSinkSlot(initialFileSink, "json", logPath)
	handler := diag.New(stderrSink, fileSink.Handler(), ringHandler)
	applyLaunchLevel(handler, flags)
	handler.HoldBelowFloor(diag.DefaultBootHoldLimit) // until the configured level is read (boot_hold.go)
	handler.SetModules(flags.debugModules)
	log := slog.New(handler).With("session_id", sessionID)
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
		return failBoot(ctx, log, "homes-open", err, nil, fileSink, stderrSink, flags)
	}
	openedHomes = l
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "homes-open", "data_root", cfg.DataRoot)
	bootClock.mark("homes-open")

	authority, startConfig, stopConfig, err := openLiveConfig(ctx, l, cfg, flags, profile.options, log, handler, loggingConsumer{slot: fileSink, diagnostics: diagnostics})
	if err != nil {
		return failBoot(ctx, log, "config-authority", err, l, fileSink, stderrSink, flags)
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
		return failBoot(ctx, log, stageErr.stage, stageErr.err, l, fileSink, stderrSink, flags)
	}
	usageStore, transcripts, st := stores.usage, stores.transcripts, stores.standing
	if err := registerBootDiagnostics(diagnostics, sessionID, bootStarted, cfg, sources, gate, l, logsDir); err != nil {
		drainStores()
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, "diagnostic-wiring", err, l, fileSink, stderrSink, flags)
	}
	if err := registerDurabilityDiagnostics(diagnostics, l, transcripts, authority); err != nil {
		drainStores()
		abandonBootWindowPrelude(prelude, log)
		return failBoot(ctx, log, "diagnostic-wiring", err, l, fileSink, stderrSink, flags)
	}

	if flags.dumpTranscript || flags.noWindow {
		awaitBootEnvironment(environment, environmentStarted, "headless", log)
		prevDiag.start("headless") // no window to wait for
		runCtx, stopRun := withRunDeadline(ctx, flags.exitAfterSeconds)
		defer stopRun()
		closeOwner := releaseInstance(instance, log)
		err := runHeadless(runCtx, flags, stdout, l, usageStore, authority, startConfig, st.ConversationID, instance, log)
		stopConfig()
		if err != nil {
			if exitDeadlineExpired(runCtx, flags.exitAfterSeconds) && err == context.DeadlineExceeded {
				log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "run-complete", "reason", "exit-after-seconds")
				return shutdown(log, l, fileSink, stderrSink, closeOwner)
			}
			return failBoot(ctx, log, "headless", err, l, fileSink, stderrSink, flags, closeOwner)
		}
		return shutdown(log, l, fileSink, stderrSink, closeOwner)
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
