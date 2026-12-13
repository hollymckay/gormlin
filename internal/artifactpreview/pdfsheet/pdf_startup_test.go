package pdfsheet

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klippa-app/go-pdfium"
)

// The renderer starts once per process, so these tests swap in a startup they
// control and put the package back as they found it (a fresh, unstarted
// renderer with the real compile) when they finish.

type startupLines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *startupLines) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *startupLines) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func (s *startupLines) count(level, msg string) int {
	n := 0
	for _, line := range strings.Split(s.String(), "\n") {
		if strings.Contains(line, "level="+level) && strings.Contains(line, `msg="`+msg+`"`) {
			n++
		}
	}
	return n
}

// waitLine waits for the startup owner's closing line: it logs after the
// startup returns, on its own goroutine.
func (s *startupLines) waitLine(t *testing.T, level, msg string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); s.count(level, msg) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s %q line: %s", level, msg, s.String())
		}
	}
}

type fakeStartup struct {
	release chan func() (pdfium.Pool, error)
}

func resetRenderer() {
	renderer.once = sync.Once{}
	renderer.done, renderer.stuck, renderer.reported, renderer.started, renderer.guard = nil, nil, nil, time.Time{}, 0
	renderer.pool, renderer.err = nil, nil
}

// controlStartup makes the next startup block until the test releases it, with
// the given runaway guard, and logs to the returned lines.
func controlStartup(t *testing.T, guard time.Duration) (*fakeStartup, *startupLines) {
	t.Helper()
	realInit, realGuard, realLog := initRenderer, startupGuard, startupLog
	f := &fakeStartup{release: make(chan func() (pdfium.Pool, error), 1)}
	lines := &startupLines{}
	resetRenderer()
	initRenderer = func() (pdfium.Pool, error) { return (<-f.release)() }
	startupGuard = guard
	logger := slog.New(slog.NewTextHandler(lines, &slog.HandlerOptions{Level: slog.LevelDebug}))
	startupLog = func() *slog.Logger { return logger }
	t.Cleanup(func() {
		select {
		case f.release <- func() (pdfium.Pool, error) { return nil, errors.New("test ended") }:
		default:
		}
		if renderer.reported != nil {
			<-renderer.reported // the owner has finished its report; nothing of this startup is still running
		}
		initRenderer, startupGuard, startupLog = realInit, realGuard, realLog
		resetRenderer()
	})
	return f, lines
}

func waiters(n int, wait time.Duration) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = WaitPDFRenderer(context.Background(), wait) }()
	}
	wg.Wait()
	return errs
}

func wantCode(t *testing.T, errs []error, code, cause string) {
	t.Helper()
	for i, err := range errs {
		var e *Error
		if !errors.As(err, &e) || e.Code != code || !strings.Contains(err.Error(), cause) {
			t.Fatalf("waiter %d: got %v, want %s naming %q", i, err, code, cause)
		}
	}
}

// A request that arrives while startup is still within its guard answers
// "still starting" after its own short wait, so the desktop gets a typed reply
// inside its budget; the startup is neither reported nor stopped.
func TestPDFStartupStillStartingAnswersWithinTheWait(t *testing.T) {
	f, lines := controlStartup(t, time.Minute)
	began := time.Now()
	errs := waiters(3, 50*time.Millisecond)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("waiters took %s, want about their 50ms wait", took)
	}
	wantCode(t, errs, "ERR-PREVIEW-PDF-STARTING", "still starting")
	if lines.count("WARN", "PDF renderer startup stuck past its guard")+lines.count("ERROR", "PDF renderer startup failed") != 0 {
		t.Fatalf("a startup within its guard was reported as a failure: %s", lines.String())
	}
	f.release <- func() (pdfium.Pool, error) { return nil, nil }
	if err := WaitPDFRenderer(context.Background(), time.Minute); err != nil {
		t.Fatalf("after startup returned: %v", err)
	}
	lines.waitLine(t, "DEBUG", "artifact PDF renderer started")
	if lines.count("INFO", "PDF renderer started after its guard") != 0 {
		t.Fatalf("an on-time start logged a recovery: %s", lines.String())
	}
}

// A startup that outruns its guard is one stuck startup however many requests
// wait on it: one WARN from the owner, waiters fail fast, and when it comes
// back one INFO recovery receipt.
func TestPDFStartupStuckReportsOnceThenRecovers(t *testing.T) {
	f, lines := controlStartup(t, 50*time.Millisecond)
	began := time.Now()
	errs := waiters(3, time.Minute)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("waiters on a stuck startup took %s, want about the 50ms guard", took)
	}
	wantCode(t, errs, "ERR-PREVIEW-PDF-STARTUP", "startup limit 50ms")
	wantCode(t, waiters(3, time.Minute), "ERR-PREVIEW-PDF-STARTUP", "startup limit 50ms")
	// The owner logs the WARN; a waiter can fail fast before that line is written.
	lines.waitLine(t, "WARN", "PDF renderer startup stuck past its guard")
	if n := lines.count("WARN", "PDF renderer startup stuck past its guard"); n != 1 {
		t.Fatalf("stuck startup logged %d WARN lines, want 1: %s", n, lines.String())
	}
	f.release <- func() (pdfium.Pool, error) { return nil, nil }
	lines.waitLine(t, "INFO", "PDF renderer started after its guard")
	if err := WaitPDFRenderer(context.Background(), time.Minute); err != nil {
		t.Fatalf("after the late start: %v", err)
	}
	if !strings.Contains(lines.String(), "recovered=true") || lines.count("ERROR", "PDF renderer startup failed") != 0 ||
		lines.count("WARN", "PDF renderer startup stuck past its guard") != 1 {
		t.Fatalf("late start not reported as one stuck startup and its recovery: %s", lines.String())
	}
}

// A stuck startup that then fails is one WARN and one ERROR with its cause.
func TestPDFStartupStuckThenFailedIsOneError(t *testing.T) {
	f, lines := controlStartup(t, 50*time.Millisecond)
	wantCode(t, waiters(3, time.Minute), "ERR-PREVIEW-PDF-STARTUP", "startup limit 50ms")
	f.release <- func() (pdfium.Pool, error) { return nil, errors.New("wasm compile: out of memory") }
	lines.waitLine(t, "ERROR", "PDF renderer startup failed")
	wantCode(t, waiters(3, time.Minute), "ERR-PREVIEW-PDF-STARTUP-FAILED", "wasm compile: out of memory")
	if lines.count("WARN", "PDF renderer startup stuck past its guard") != 1 || lines.count("ERROR", "PDF renderer startup failed") != 1 ||
		!strings.Contains(lines.String(), "cause_type=pdf_startup_failed") || !strings.Contains(lines.String(), "late=true") {
		t.Fatalf("stuck-then-failed startup not reported once each: %s", lines.String())
	}
}

// A startup that fails in time is one ERROR with its cause, not one per waiter.
// Waiters get ERR-PREVIEW-PDF-STARTUP-FAILED, the code of a failure the
// startup owner already reported, so no caller reports it again.
func TestPDFStartupFailureIsOneErrorForAllWaiters(t *testing.T) {
	f, lines := controlStartup(t, time.Minute)
	f.release <- func() (pdfium.Pool, error) { return nil, errors.New("wasm compile: bad module") }
	wantCode(t, waiters(5, time.Minute), "ERR-PREVIEW-PDF-STARTUP-FAILED", "wasm compile: bad module")
	lines.waitLine(t, "ERROR", "PDF renderer startup failed")
	if lines.count("ERROR", "PDF renderer startup failed") != 1 || lines.count("WARN", "PDF renderer startup stuck past its guard") != 0 {
		t.Fatalf("one failed startup must be one ERROR: %s", lines.String())
	}
}

// A panic in the compile is contained as a typed startup failure: waiters get
// ERR-PREVIEW-PDF-STARTUP-FAILED naming the panic and the owner logs one ERROR.
func TestPDFStartupPanicIsATypedFailure(t *testing.T) {
	f, lines := controlStartup(t, time.Minute)
	f.release <- func() (pdfium.Pool, error) { panic("wazero: unreachable") }
	wantCode(t, waiters(3, time.Minute), "ERR-PREVIEW-PDF-STARTUP-FAILED", "PDF renderer startup panicked: wazero: unreachable")
	lines.waitLine(t, "ERROR", "PDF renderer startup failed")
	if lines.count("ERROR", "PDF renderer startup failed") != 1 || !strings.Contains(lines.String(), "cause_type=pdf_startup_panic") ||
		!strings.Contains(lines.String(), "stack=") {
		t.Fatalf("startup panic not reported as one typed failure with its stack: %s", lines.String())
	}
}
