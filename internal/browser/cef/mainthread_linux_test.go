//go:build linux && !ceftrustedinput

package cef

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// wedgedShutdownChildEnv names the receipt log of the test binary run as the child whose main thread is wedged during its starter's shutdown.
const wedgedShutdownChildEnv = "GORMLIN_TEST_WEDGED_SHUTDOWN_CHILD"

// wedgedShutdownDeadline is the fixture's starter deadline; production's is cmd/gormlin's headlessHostStopTimeout, 30 s.
const wedgedShutdownDeadline = 300 * time.Millisecond

// shutdownRequestSignal closes requested at the host's first "cef.shutdown.requested" receipt, which every shutdown attempt writes when it begins.
type shutdownRequestSignal struct {
	slog.Handler
	once      *sync.Once
	requested chan struct{}
}

// Enabled is true because the discarding handler it wraps would otherwise keep every record from Handle.
func (s shutdownRequestSignal) Enabled(context.Context, slog.Level) bool { return true }

func (s shutdownRequestSignal) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "cef.shutdown.requested" {
		s.once.Do(func() { close(s.requested) })
	}
	return s.Handler.Handle(ctx, record)
}

// A host whose starter owns
// its shutdown gets exactly that one attempt. A responsive main-thread loop
// with that host attached returns ErrStarterShutdownIncomplete without a second
// shutdown; when native shutdown wedges the main thread, the process still
// exits with an error and its receipt, even with stderr full and undrained.
func TestMainThreadLoopStartsNoShutdownOfAStarterOwnedHost(t *testing.T) {
	if logPath := os.Getenv(wedgedShutdownChildEnv); logPath != "" {
		runWedgedShutdownChild(t.TempDir(), logPath)
	}
	t.Run("attached_only", checkAttachedOnlyHostGetsNoSecondShutdown)
	t.Run("wedged_with_full_stderr", checkWedgedChildExitsBounded)
}

func checkAttachedOnlyHostGetsNoSecondShutdown(t *testing.T) {
	signal := shutdownRequestSignal{Handler: slog.DiscardHandler, once: &sync.Once{}, requested: make(chan struct{})}
	host, err := AllocateHost(Options{CachePath: filepath.Join(t.TempDir(), "content"), Log: slog.New(signal), StarterOwnsShutdown: true})
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan error, 1)
	go func() {
		returned <- RunMainThread(func() error {
			// The host is attached to the loop but not active, as after a start, and the application
			// returns with it attached, as after a failed attempt. The engine is never started, so no CEF call is made.
			attached := make(chan struct{})
			if err := dispatchOnMain(func() {
				activeMainThread.Load().host = host
				close(attached)
			}); err != nil {
				return err
			}
			<-attached
			return nil
		})
	}()
	select {
	case err := <-returned:
		if !errors.Is(err, ErrStarterShutdownIncomplete) {
			t.Fatalf("main-thread loop returned %v, want ErrStarterShutdownIncomplete", err)
		}
	case <-signal.requested:
		t.Fatal("the main-thread loop began a second shutdown of a host whose starter owns its shutdown")
	case <-time.After(5 * time.Second):
		t.Fatal("the main-thread loop neither returned nor began a shutdown within 5 s")
	}
	select {
	case <-signal.requested:
		t.Fatal("a shutdown of the starter-owned host began after the main-thread loop returned")
	default:
	}
}

func checkWedgedChildExitsBounded(t *testing.T) {
	dir := t.TempDir()
	logPath, outPath := filepath.Join(dir, "receipts.log"), filepath.Join(dir, "stdout.txt")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stderr := fullPipe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainThreadLoopStartsNoShutdownOfAStarterOwnedHost$")
	cmd.Env = append(os.Environ(), wedgedShutdownChildEnv+"="+logPath)
	cmd.Stdout, cmd.Stderr = out, stderr
	runErr := cmd.Run()
	raw, _ := os.ReadFile(logPath) // the child's own receipts, bounded by its 5 s life
	output := string(raw)
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(runErr, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("wedged child: %v (deadline %v), want exit status 1 within 5 s; receipts:\n%s", runErr, ctx.Err(), output)
	}
	if n := strings.Count(output, "msg=cef.shutdown.requested"); n != 1 {
		t.Fatalf("wedged child began %d shutdowns, want the starter's one; receipts:\n%s", n, output)
	}
	if !strings.Contains(output, "msg=cef.shutdown.abandoned") || !strings.Contains(output, "retired=false") {
		t.Fatalf("wedged child exited without the abandonment receipt; receipts:\n%s", output)
	}
	if strings.Contains(output, "main thread returned") {
		t.Fatalf("the wedged main thread returned; receipts:\n%s", output)
	}
}

// fullPipe returns the blocking write end of a pipe whose buffer is already
// full and which nobody drains, so any write to it blocks forever.
func fullPipe(t *testing.T) *os.File {
	var fds [2]int
	if err := syscall.Pipe2(fds[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	r, w := os.NewFile(uintptr(fds[0]), "stderr-r"), os.NewFile(uintptr(fds[1]), "stderr-w")
	t.Cleanup(func() { r.Close(); w.Close() })
	if err := syscall.SetNonblock(fds[1], true); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 4096)
	for filled := 0; ; filled += len(chunk) {
		if filled > 16<<20 {
			t.Fatal("pipe accepted 16 MiB without filling")
		}
		if _, err := syscall.Write(fds[1], chunk); err == syscall.EAGAIN {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.SetNonblock(fds[1], false); err != nil {
		t.Fatal(err)
	}
	return w
}

// runWedgedShutdownChild attaches a starter-owned host, blocks the main thread
// as a native shutdown that never returns would, and runs the starter's one
// Host.Shutdown under the fixture deadline. Receipts go to logPath because
// stderr is full; the engine is never started, so no CEF call is made.
func runWedgedShutdownChild(dir, logPath string) {
	logFile, err := os.Create(logPath)
	if err != nil {
		os.Exit(2)
	}
	host, err := AllocateHost(Options{CachePath: filepath.Join(dir, "content"), Log: slog.New(slog.NewTextHandler(logFile, nil)), StarterOwnsShutdown: true})
	if err != nil {
		fmt.Fprintln(logFile, "allocate host:", err)
		os.Exit(2)
	}
	err = RunMainThread(func() error {
		attached, wedged := make(chan struct{}), make(chan struct{})
		if err := dispatchOnMain(func() {
			activeMainThread.Load().host = host
			setActiveHost(host)
			close(attached)
		}); err != nil {
			return err
		}
		<-attached
		if err := dispatchOnMain(func() { close(wedged); <-make(chan struct{}) }); err != nil {
			return err
		}
		<-wedged
		ctx, cancel := context.WithTimeout(context.Background(), wedgedShutdownDeadline)
		defer cancel()
		return host.Shutdown(ctx)
	})
	fmt.Fprintln(logFile, "main thread returned:", err)
	os.Exit(3)
}
