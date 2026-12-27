//go:build linux

package main

// browser_mcp_process_fixture_linux_test.go covers worker subprocess fixtures.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/jeffpierce/gormlin/internal/browser/mcpbound"
	"github.com/jeffpierce/gormlin/internal/singleinstance"
)

const (
	// browserMCPProcessModeEnv selects the role a re-executed test binary plays: boot, helper, fork, linger or supervise.
	browserMCPProcessModeEnv = "GORMLIN_TEST_BROWSER_MCP_PROCESS_MODE"
	browserMCPProcessDirEnv  = "GORMLIN_TEST_BROWSER_MCP_PROCESS_DIR"
	// browserMCPFixtureKey is a second variable that must reach CEF's helper unchanged beside the overwritten bus address.
	browserMCPFixtureKey   = "GORMLIN_TEST_BROWSER_MCP_FIXTURE_KEY"
	browserMCPFixtureValue = "fixture-survives"
	browserMCPCallerBus    = "unix:path=/nonexistent/caller-bus"
	// browserMCPSiblingEnv carries the supervisor's sibling pid to the boot child, whose fake procfs claims it.
	browserMCPSiblingEnv = "GORMLIN_TEST_BROWSER_MCP_SIBLING"
	// browserMCPRendezvous bounds one fixture-internal handoff between processes that are already running.
	browserMCPRendezvous = 5 * time.Second
	// browserMCPStderrLimit bounds the boot child's stderr the supervisor records.
	browserMCPStderrLimit = 1 << 20
)

// browserMCPProcessFixture runs the role a re-executed test binary was given and exits; in the test itself it returns.
func browserMCPProcessFixture(test string) {
	mode := os.Getenv(browserMCPProcessModeEnv)
	if mode == "" {
		return
	}
	dir := os.Getenv(browserMCPProcessDirEnv)
	if test == frontRetirementTest {
		time.AfterFunc(10*time.Second, func() { os.Exit(3) })
	}
	role, arg, _ := strings.Cut(mode, ":")
	switch role {
	case "boot":
		os.Exit(browserMCPFixtureBoot(test, dir, arg))
	case "helper":
		os.Exit(browserMCPFixtureHelper(dir))
	case "fork":
		code := browserMCPFixtureFork(test)
		if test == frontRetirementTest && code == 0 {
			<-time.After(browserMCPRendezvous)
		}
		os.Exit(code)
	case "linger":
		browserMCPFixtureLinger()
	case "supervise":
		os.Exit(browserMCPFixtureSupervise(test, dir, arg))
	}
	fmt.Fprintf(os.Stderr, "unknown fixture mode %q\n", mode)
	os.Exit(2)
}

// browserMCPFixtureCommand re-executes this test binary in mode over env; the mode appended last wins over an inherited one.
func browserMCPFixtureCommand(test, mode string, env []string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(env[:len(env):len(env)], browserMCPProcessModeEnv+"="+mode)
	return cmd
}

// browserMCPChildEnv is the test's environment with a scratch home, the fixture key, and the bus address absent or set to bus.
func browserMCPChildEnv(dir string, bus *string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case browserMCPBusKey, browserMCPFixtureKey, browserMCPProcessModeEnv, browserMCPProcessDirEnv:
			continue
		}
		env = append(env, kv)
	}
	home := filepath.Join(dir, "home")
	env = append(env, browserMCPProcessDirEnv+"="+dir, browserMCPFixtureKey+"="+browserMCPFixtureValue, "HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"), "XDG_STATE_HOME="+filepath.Join(home, "xdg-state"))
	if bus != nil {
		env = append(env, browserMCPBusKey+"="+*bus)
	}
	return env
}

// browserMCPEnvironment is what one process saw: the bus address, whether it was set, the fixture key, and its subreaper flag.
type browserMCPEnvironment struct {
	Code      int
	Bus       string
	BusSet    bool
	Fixture   string
	Subreaper int32
}

func browserMCPObserveEnvironment(code int) browserMCPEnvironment {
	bus, set := os.LookupEnv(browserMCPBusKey)
	var subreaper int32
	_ = unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&subreaper)), 0, 0, 0)
	return browserMCPEnvironment{Code: code, Bus: bus, BusSet: set, Fixture: os.Getenv(browserMCPFixtureKey), Subreaper: subreaper}
}

func browserMCPWriteJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// browserMCPReadJSON reads at most 2 MiB of a result file.
func browserMCPReadJSON(path string, value any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewDecoder(io.LimitReader(f, 2<<20)).Decode(value)
}

// browserMCPFixtureBoot is the re-executed boot: route mcp, plain or windowed, with the fake CEF start of scenario.
func browserMCPFixtureBoot(test, dir, arg string) int {
	route, scenario, _ := strings.Cut(arg, ":")
	if scenario != "env" { // the supervisor's report and go pipes must not leak into the fake CEF's descendants
		unix.CloseOnExec(3)
		unix.CloseOnExec(4)
	}
	if scenario == "front" {
		var f mcpbound.Front
		if err := ownBrowserFrontChildren(&f); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		pid, fd, err := browserMCPFixtureDescendant(test)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer unix.Close(fd)
		adopted, err := browserMCPIsChild(fd)
		if err != nil || !adopted || browserMCPPidfdExited(fd) {
			fmt.Fprintf(os.Stderr, "adopted=%t alive=%t error=%v", adopted, !browserMCPPidfdExited(fd), err)
			return 1
		}
		if err := f.Reap(); err != nil || unix.Kill(pid, 0) != unix.ESRCH {
			fmt.Fprintf(os.Stderr, "front did not reap the adopted child: %v", err)
			return 1
		}
		return 0
	}
	browserMCPEngine = browserMCPFakeEngine(test, dir, scenario)
	switch scenario {
	case "drain-error":
		browserMCPDrainTimeout = 0
	case "foreign-proc":
		browserMCPProcRoot = filepath.Join(dir, "proc")
	case "expire": // the deadline passes the moment the descendant is reaped, before the drain's next probe
		browserMCPNow = func() time.Time {
			var info unix.Siginfo
			fd := browserMCPFixtureDescendantFD
			if fd >= 0 && errors.Is(unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil), unix.ECHILD) {
				return time.Now().Add(time.Hour)
			}
			return time.Now()
		}
	}
	missing := Gate{ReleaseDir: filepath.Join(dir, "no-cef"), EngineMissing: true, Reason: "fixture: no CEF library"}
	flags, gate := cliFlags{dataRoot: filepath.Join(dir, "state"), exitAfterSeconds: -1}, Gate{}
	switch route {
	case "mcp":
		flags.noWindow, flags.browserMCP = true, true
	case "plain":
		flags.noWindow, flags.exitAfterSeconds, gate = true, 0, missing
	case "windowed":
		gate = missing
	}
	// Non-MCP controls hold the fixture root without touching the host's activation socket directory.
	selectProfile := func(ctx context.Context, flags cliFlags, log *slog.Logger) (cliFlags, bootProfile, string, error) {
		flags, profile, stage, err := selectBootProfile(ctx, flags, log)
		if err == nil && !flags.browserMCP {
			if err := os.Chmod(dir, 0o700); err != nil {
				return flags, profile, "single-instance", err
			}
			profile.instance, err = singleinstance.AcquireLock(profile.root, filepath.Join(dir, "locks"), log)
			if err != nil {
				stage = "single-instance"
			}
		}
		return flags, profile, stage, err
	}
	code := bootWithProfile(flags, os.Stdout, os.Stderr, gate, nil, selectProfile)
	mask := unix.Umask(0)
	unix.Umask(mask)
	if err := browserMCPWriteJSON(filepath.Join(dir, "mask.json"), mask); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: write mask.json: %v\n", err)
		return 2
	}
	if err := browserMCPWriteJSON(filepath.Join(dir, "boot.json"), browserMCPObserveEnvironment(code)); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: write boot.json: %v\n", err)
		return 2
	}
	return code
}

// browserMCPFixtureHelper is the helper the fake CEF start launches: it records the environment it inherited.
func browserMCPFixtureHelper(dir string) int {
	if err := browserMCPWriteJSON(filepath.Join(dir, "helper.json"), browserMCPObserveEnvironment(0)); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: write helper.json: %v\n", err)
		return 2
	}
	return 0
}

// browserMCPFakeHost stands for the started CEF host; its native stop returns at once and records whether the descendant was still alive.
type browserMCPFakeHost struct {
	descendant int
	stops      *atomic.Int32
}

func (h browserMCPFakeHost) Shutdown(context.Context) error {
	if h.stops != nil {
		h.stops.Add(1)
	}
	if h.descendant >= 0 {
		fmt.Fprintf(os.Stderr, "browser-mcp-fixture native_stop=returned descendant_alive=%v\n", !browserMCPPidfdExited(h.descendant))
	}
	return nil
}
