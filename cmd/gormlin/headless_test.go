package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/config"
)

// fakeHeadlessHost stands in for *cef.Host, which needs the CEF library and the process's main-thread loop that go test has not got.
type fakeHeadlessHost struct {
	shutdowns     atomic.Int32
	contextLive   atomic.Bool // the shutdown was given a context that had not ended
	contextBound  atomic.Bool // and one whose deadline is inside the 175 s bound
	stalled       bool        // the shutdown does not finish before its deadline
	shutdownError error
}

func (h *fakeHeadlessHost) Shutdown(ctx context.Context) error {
	h.shutdowns.Add(1)
	h.contextLive.Store(ctx.Err() == nil)
	deadline, bounded := ctx.Deadline()
	h.contextBound.Store(bounded && time.Until(deadline) <= 175*time.Second)
	if h.stalled && bounded {
		return context.DeadlineExceeded // what Host.Shutdown returns at its context's deadline, without the wait
	}
	if h.stalled {
		return errors.New("fixture: a stalled shutdown with no deadline never returns")
	}
	return h.shutdownError
}

// headlessRun records the browser MCP host start and its returned shutdown.
type headlessRun struct {
	t       *testing.T
	ctx     context.Context
	cancel  context.CancelFunc
	started headlessStart
	err     error
	starts  atomic.Int32
	options cef.Options
	log     *lockedBuffer
}

// headlessFixture controls the gate, host start and context.
type headlessFixture struct {
	gate    Gate
	start   func() (headlessHost, error)
	context func(context.Context) (context.Context, context.CancelFunc) // nil leaves the run without a deadline
}

// expiringContext is a run context whose deadline the test passes on demand, so no case waits on a clock.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func newExpiringContext() *expiringContext { return &expiringContext{done: make(chan struct{})} }

func (c *expiringContext) over(parent context.Context) (context.Context, context.CancelFunc) {
	c.Context = parent
	return c, func() {}
}

func (c *expiringContext) expire()               { close(c.done) }
func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func startHeadlessRun(t *testing.T, fixture headlessFixture) *headlessRun {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	run := &headlessRun{t: t, log: &lockedBuffer{}}
	log := slog.New(slog.NewJSONHandler(run.log, nil))
	run.ctx, run.cancel = context.WithCancel(context.Background())
	t.Cleanup(run.cancel)
	if fixture.context != nil {
		var stop context.CancelFunc
		run.ctx, stop = fixture.context(run.ctx)
		t.Cleanup(stop)
	}
	browser := headlessBrowser{gate: fixture.gate, start: func(_ context.Context, opts cef.Options) (headlessHost, error) {
		run.starts.Add(1)
		run.options = opts
		return fixture.start()
	}}
	run.started, run.err = startHeadlessHost(run.ctx, browser, t.TempDir(), log)
	return run
}

func (r *headlessRun) result() error {
	if r.err != nil {
		return r.err
	}
	return r.started.stop()
}

func (r *headlessRun) shutDownOnce(host *fakeHeadlessHost) {
	r.t.Helper()
	if starts, shutdowns := r.starts.Load(), host.shutdowns.Load(); starts != 1 || shutdowns != 1 {
		r.t.Fatalf("host starts=%d shutdowns=%d, want 1 and 1; log:\n%s", starts, shutdowns, r.log.String())
	}
	if !host.contextLive.Load() {
		r.t.Fatal("the shutdown was given an ended context: it would wait for nothing")
	}
	if !host.contextBound.Load() {
		r.t.Fatal("the shutdown has no deadline inside 175 s: a stalled CEF shutdown would block the exit without a bound")
	}
}

func startedHost(host *fakeHeadlessHost) func() (headlessHost, error) {
	return func() (headlessHost, error) { return host, nil }
}

// A failed start cleans up its host; a successful start transfers shutdown to the caller.
func TestStartHeadlessHostShutdown(t *testing.T) {
	t.Run("context end", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		run := startHeadlessRun(t, headlessFixture{start: startedHost(host)})
		if starts, shutdowns := run.starts.Load(), host.shutdowns.Load(); starts != 1 || shutdowns != 0 {
			t.Fatalf("while the run serves: host starts=%d shutdowns=%d, want 1 and 0", starts, shutdowns)
		}
		run.cancel()
		if err := run.result(); err != nil {
			t.Fatalf("run ended by its context: %v", err)
		}
		run.shutDownOnce(host)
	})

	t.Run("own return", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		run := startHeadlessRun(t, headlessFixture{start: startedHost(host)})
		if err := run.result(); err != nil {
			t.Fatalf("stop host: %v", err)
		}
		run.shutDownOnce(host)
	})

	t.Run("failed start that returns a host", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		cause := errors.New("controlled start failure")
		run := startHeadlessRun(t, headlessFixture{start: func() (headlessHost, error) { return host, cause }})
		if err := run.result(); !errors.Is(err, cause) {
			t.Fatalf("failed start: err=%v, want it to carry %v", err, cause)
		}
		run.shutDownOnce(host) // starts == 1 also shows that the start is not retried
		if run.started.host != nil {
			t.Fatal("a failed start returned a host")
		}
	})

	t.Run("failed start that returns no host", func(t *testing.T) {
		cause := errors.New("controlled start failure")
		run := startHeadlessRun(t, headlessFixture{start: func() (headlessHost, error) { return nil, cause }})
		if err := run.result(); !errors.Is(err, cause) || run.starts.Load() != 1 || run.started.host != nil {
			t.Fatalf("failed start: err=%v starts=%d, want %v, 1 and no host", err, run.starts.Load(), cause)
		}
	})

	t.Run("stalled shutdown is one bounded attempt", func(t *testing.T) {
		host := &fakeHeadlessHost{stalled: true}
		run := startHeadlessRun(t, headlessFixture{start: startedHost(host)})
		if err := run.result(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run whose host shutdown stalled: err=%v, want it to carry the attempt's deadline", err)
		}
		run.shutDownOnce(host)
	})

	t.Run("failed shutdown is reported", func(t *testing.T) {
		host := &fakeHeadlessHost{shutdownError: errors.New("controlled shutdown failure")}
		run := startHeadlessRun(t, headlessFixture{start: startedHost(host)})
		if err := run.result(); !errors.Is(err, host.shutdownError) {
			t.Fatalf("run whose host shutdown failed: err=%v, want it to carry %v", err, host.shutdownError)
		}
		run.shutDownOnce(host)
	})
}

// Boot recognizes only the bare deadline error as a clean exit.
func TestStartHeadlessHostKeepsTheRunDeadlineACleanExit(t *testing.T) {
	bootDeadline := func(seconds int) func(context.Context) (context.Context, context.CancelFunc) {
		return func(ctx context.Context) (context.Context, context.CancelFunc) { return withRunDeadline(ctx, seconds) }
	}
	cleanExit := func(t *testing.T, run *headlessRun, err error) {
		t.Helper()
		// The two conditions cmd/gormlin/boot.go tests before it logs run-complete instead of failing the boot.
		if !exitDeadlineExpired(run.ctx, 0) || err != context.DeadlineExceeded {
			t.Fatalf("run ended by its deadline: err=%#v (%v), want exactly context.DeadlineExceeded", err, err)
		}
	}

	t.Run("expired before the start", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		run := startHeadlessRun(t, headlessFixture{context: bootDeadline(0), start: startedHost(host)})
		cleanExit(t, run, run.result())
		if run.starts.Load() != 0 || run.started.host != nil {
			t.Fatalf("starts=%d on an expired run, want no start or host", run.starts.Load())
		}
	})

	t.Run("expired during the start", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		deadline := newExpiringContext()
		run := startHeadlessRun(t, headlessFixture{context: deadline.over, start: func() (headlessHost, error) {
			deadline.expire()
			return host, deadline.Err() // cef.Start returns the context's error and the host it allocated
		}})
		cleanExit(t, run, run.result())
		run.shutDownOnce(host)
		if run.started.host != nil {
			t.Fatal("the expired start returned a host")
		}
	})
}

// An unavailable engine leaves the browser MCP server one reason and no host.
func TestStartHeadlessHostWithoutTheBrowserRuntime(t *testing.T) {
	skipLines := func(log string) int {
		return strings.Count(log, `"stage":"headless-browser-host","status":"skipped"`)
	}

	t.Run("gate reports the engine unusable", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		// The gate's shape for a library that is present and failed to load (cefgate.go#runCEFProcessGate).
		gate := Gate{ReleaseDir: "/fixture/cef", EngineMissing: true, Reason: "cef: engine missing or unusable under release directory: rc=-1004"}
		run := startHeadlessRun(t, headlessFixture{gate: gate, start: startedHost(host)})
		run.cancel()
		if err := run.result(); err != nil {
			t.Fatalf("run without the runtime: %v", err)
		}
		log := run.log.String()
		if run.starts.Load() != 0 || host.shutdowns.Load() != 0 || skipLines(log) != 1 ||
			!strings.Contains(log, `"reason":"`+gate.Reason+`"`) {
			t.Fatalf("starts=%d shutdowns=%d skip lines=%d, want 0, 0 and 1 with the gate's reason; log:\n%s",
				run.starts.Load(), host.shutdowns.Load(), skipLines(log), log)
		}
	})

	t.Run("start reports the library never loaded", func(t *testing.T) {
		host := &fakeHeadlessHost{}
		run := startHeadlessRun(t, headlessFixture{start: func() (headlessHost, error) {
			return host, errors.Join(cef.ErrEngineMissing, errors.New("rc=-1001"))
		}})
		if err := run.result(); err != nil {
			t.Fatalf("run whose start reported a missing engine: %v", err)
		}
		run.shutDownOnce(host)
		if log := run.log.String(); skipLines(log) != 1 || run.started.missing == nil || run.started.host != nil {
			t.Fatalf("want one skip line, a missing engine and no host; log:\n%s", log)
		}
	})
}

// A --no-window run reaches provider startup without touching the browser host.
func TestRunHeadlessServicesWithoutBrowserHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	output := &lockedBuffer{}
	log := slog.New(slog.NewJSONHandler(output, nil))
	authority := config.NewAuthority(config.Defaults().WithDataRoot(t.TempDir()), log)
	t.Cleanup(authority.Close)
	// An ended run: the services return at their first context check, before any provider, MCP client or Palace.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runHeadless(ctx, cliFlags{noWindow: true, exitAfterSeconds: -1}, io.Discard, nil, nil, authority,
		func() error { return nil }, "", nil, log)
	if err != context.Canceled {
		t.Fatalf("ended run: err=%v, want context.Canceled", err)
	}
	if strings.Contains(output.String(), `"stage":"headless-browser-host"`) {
		t.Fatal("--no-window emitted a browser host receipt")
	}
}
