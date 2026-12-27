package main

// headless_host.go covers windowless host startup.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// headlessHost is the part of a started CEF host that the browser MCP server owns: its shutdown.
type headlessHost interface {
	Shutdown(context.Context) error
}

// headlessBrowser is the browser MCP server's route to the CEF host: gate is the boot's
// CEF gate result, and start is cef.Start, which may return a host together
// with an error.
type headlessBrowser struct {
	gate  Gate
	start func(context.Context, cef.Options) (headlessHost, error)
}

// headlessHostOptions adds what one platform's windowless start needs; nil adds nothing.
var headlessHostOptions func(cef.Options) cef.Options

// headlessHostStopTimeout bounds the one shutdown attempt; it runs after the run's context has ended.
const headlessHostStopTimeout = 30 * time.Second

func cefHeadlessBrowser(gate Gate) headlessBrowser {
	return headlessBrowser{gate: gate, start: func(ctx context.Context, opts cef.Options) (headlessHost, error) {
		host, err := cef.Start(ctx, opts)
		if host == nil {
			return nil, err // a nil *cef.Host in the interface would read as a host to shut down
		}
		go func() { // nothing reads browser events yet, and an unread full channel logs every later event as dropped
			for {
				select {
				case <-host.Events():
				case <-host.Retired():
					return
				}
			}
		}()
		return host, err
	}}
}

// headlessStart is what startHeadlessHost leaves its caller: stop, which the
// caller runs exactly once, and either the started host or the reason the
// engine is missing. A host that a failed start left behind is never here;
// unstopped marks the failed start whose leftover host did not shut down.
type headlessStart struct {
	host      headlessHost
	missing   *ErrBrowserEngineMissing
	stop      func() error
	unstopped bool
}

// startHeadlessHost starts the windowless CEF host with no shell and no window
// and returns its one shutdown, which the caller runs exactly once. A gate
// that reports the engine missing starts nothing and is one logged reason; a
// start failure is returned once, after a host the failed start left behind
// has been shut down. A run context that has ended is returned as it is, so
// the boot still reads an expired --exit-after-seconds as a clean exit.
func startHeadlessHost(ctx context.Context, browser headlessBrowser, dataRoot string, log *slog.Logger) (headlessStart, error) {
	skipped := func(missing *ErrBrowserEngineMissing) (headlessStart, error) {
		log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "headless-browser-host",
			"status", "skipped", "reason", missing.Reason, "effect", "no_browser_in_this_run")
		return headlessStart{missing: missing, stop: func() error { return nil }}, nil
	}
	if browser.gate.EngineMissing {
		return skipped(&ErrBrowserEngineMissing{Code: ErrCodeBrowserEngineMissing, ReleaseDir: browser.gate.ReleaseDir, Reason: browser.gate.Reason})
	}
	if err := ctx.Err(); err != nil {
		return headlessStart{}, err
	}
	opts := cef.Options{Title: "Gormlin headless", CachePath: filepath.Join(dataRoot, "browser"),
		LogPath: filepath.Join(dataRoot, "logs", "cef.log"), Log: log}
	if err := os.MkdirAll(opts.CachePath, 0o700); err != nil {
		return headlessStart{}, fmt.Errorf("headless: create CEF cache: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(opts.LogPath), 0o755); err != nil {
		return headlessStart{}, fmt.Errorf("headless: create CEF log directory: %w", err)
	}
	rotateCEFLog(log, opts.LogPath) // CEF truncates log_file on open; keep the previous run's.
	if headlessHostOptions != nil {
		opts = headlessHostOptions(opts)
	}
	host, startErr := browser.start(ctx, opts)
	// One attempt, bounded: the host is started with StarterOwnsShutdown where the
	// platform has it, so nothing starts a second one after a failure or a stall.
	shutdown := func() error {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), headlessHostStopTimeout)
		defer cancel()
		return host.Shutdown(stopCtx)
	}
	if startErr != nil {
		var stopErr error
		if host != nil {
			stopErr = shutdown()
		}
		switch {
		case stopErr != nil:
			return headlessStart{unstopped: true}, errors.Join(fmt.Errorf("headless: start CEF host: %w", startErr),
				fmt.Errorf("headless: shut down the CEF host of the failed start: %w", stopErr))
		case errors.Is(startErr, cef.ErrEngineMissing):
			return skipped(&ErrBrowserEngineMissing{Code: ErrCodeBrowserEngineMissing, Reason: startErr.Error(), Cause: startErr})
		case ctx.Err() != nil && errors.Is(startErr, ctx.Err()):
			return headlessStart{}, ctx.Err()
		}
		return headlessStart{}, fmt.Errorf("headless: start CEF host: %w", startErr)
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "headless-browser-host", "status", "started",
		"content_cache_path", opts.CachePath, "window", false)
	return headlessStart{host: host, stop: func() error {
		err := shutdown()
		if err != nil {
			err = fmt.Errorf("headless: shut down CEF host: %w", err)
		}
		log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "headless-browser-host", "status", "stopped",
			"clean", err == nil)
		return err
	}}, nil
}
