//go:build linux

// Command probe-cef-osr proves one windowless CEF paint with no display: it
// starts the CEF host, opens one agent (offscreen) browser on a local fixture
// page, and prints "osr ok: 1 paint" only after AgentSession.Capture returned a
// frame painted after its request and the browser close and the host shutdown
// both completed; every other outcome prints one "osr fail:" line naming the
// stage that blocked it.
//
// Inputs come from the environment, never flags, because CEF reads the same
// argv and rejects nothing while Go's flag package rejects CEF switches:
//   - GORMLIN_PROBE_CEF_DIR: one directory holding CEF's Release and Resources files.
//   - GORMLIN_PROBE_FIXTURE: absolute path of the fixture page.
//   - GORMLIN_PROBE_STATE: absolute scratch directory for the caches and the CEF log.
//   - GORMLIN_PROBE_LEG: "unlooped" calls Start with no main-thread loop running; "expired" calls Start with a context whose deadline has elapsed and whose cancellation is unpublished; any other value runs the paint.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

func init() { runtime.LockOSThread() } // CEF bootstrap and the main-thread loop both need the process's first thread.

func main() {
	releaseDir := os.Getenv("GORMLIN_PROBE_CEF_DIR")
	rc, err := cef.Bootstrap(releaseDir)
	if err != nil {
		fail("bootstrap", err)
	}
	if rc >= 0 {
		os.Exit(rc) // a CEF helper process finished
	}
	if os.Getenv("GORMLIN_PROBE_LEG") == "unlooped" {
		run() // with no main-thread loop running, Start must refuse naming stage main-thread-dispatch
		os.Exit(1)
	}
	paint := ""
	err = cef.RunMainThread(func() error {
		paint = run()
		return nil
	})
	if err != nil {
		fmt.Printf("osr fail: shutdown: %v\n", err)
		os.Exit(1)
	}
	if paint == "" {
		os.Exit(1) // run printed the "osr fail:" line
	}
	fmt.Printf("osr ok: 1 paint %s\n", paint) // printed only after the host shutdown returned, so a paint never masks a failed teardown
	os.Exit(0)
}

func fail(stage string, err error) {
	fmt.Printf("osr fail: %s: %v\n", stage, err)
	os.Exit(1)
}

// run returns the painted frame's facts, or "" after printing the "osr fail:" line of the stage that blocked it.
func run() string {
	fixture := os.Getenv("GORMLIN_PROBE_FIXTURE")
	state := os.Getenv("GORMLIN_PROBE_STATE")
	if !filepath.IsAbs(fixture) || !filepath.IsAbs(state) {
		fmt.Println("osr fail: config: GORMLIN_PROBE_FIXTURE and GORMLIN_PROBE_STATE must be absolute paths")
		return ""
	}
	const wait = 60 * time.Second // tools/probe-cef-osr.sh kills the process at 90 s, so this stays below it
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var startCtx context.Context = ctx
	expiredLeg := os.Getenv("GORMLIN_PROBE_LEG") == "expired"
	if expiredLeg {
		expired := elapsedUnpublished{Context: ctx, deadline: time.Now().Add(-time.Second)}
		fmt.Printf("osr stage: start context deadline elapsed %s ago, err=%v\n", time.Since(expired.deadline).Round(time.Second), expired.Err())
		startCtx = expired
	}

	host, err := cef.Start(startCtx, cef.Options{
		Title:     "probe-cef-osr",
		CachePath: filepath.Join(state, "cef-content"),
		LogPath:   filepath.Join(state, "cef.log"),
	})
	if err != nil {
		fmt.Printf("osr fail: start: %v\n", err)
		return ""
	}
	if expiredLeg {
		fmt.Println("osr fail: start: returned ready with its deadline elapsed")
		return "" // RunMainThread shuts the started host down
	}
	go func() { // the host's event channel is bounded; the probe reads no event, so it drains them
		for range host.Events() {
		}
	}()
	fmt.Println("osr stage: host started")

	page := (&url.URL{Scheme: "file", Path: fixture}).String()
	session, err := host.OpenAgentBrowser(ctx, page)
	if err != nil {
		fmt.Printf("osr fail: open agent browser: %v\n", err)
		return ""
	}
	fmt.Printf("osr stage: agent browser %d opened on %s\n", session.Handle(), page)
	paint := capture(ctx, session, wait)
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer closeCancel()
	if err := session.Close(closeCtx); err != nil {
		if paint != "" {
			fmt.Printf("osr fail: close: %v\n", err)
		}
		return ""
	}
	return paint
}

// elapsedUnpublished is a start context whose deadline has passed while its
// cancellation is unpublished (Err nil, Done open), the state a timer context
// holds between its deadline and its timer's cancel, held by construction so
// Start meets that order every run instead of by a race.
type elapsedUnpublished struct {
	context.Context
	deadline time.Time
}

func (c elapsedUnpublished) Deadline() (time.Time, bool) { return c.deadline, true }
func (elapsedUnpublished) Done() <-chan struct{}         { return nil }
func (elapsedUnpublished) Err() error                    { return nil }

// capture waits at most 2 s per attempt for a frame painted after its own
// request; the page may still be loading, so it retries until the deadline.
func capture(ctx context.Context, session *cef.AgentSession, wait time.Duration) string {
	attempts := 0
	for {
		attempts++
		shot, err := session.Capture(ctx)
		if err == nil {
			fmt.Println("osr stage: painted")
			return fmt.Sprintf("%dx%d png_bytes=%d capture_attempts=%d source=%s",
				shot.Width, shot.Height, len(shot.PNG), attempts, shot.Metadata.Source)
		}
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			fmt.Printf("osr fail: no paint within %s after %d capture attempts: %v\n", wait, attempts, err)
			return ""
		}
		fmt.Printf("osr stage: capture attempt %d: %v\n", attempts, err)
	}
}
