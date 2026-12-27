//go:build linux

package main

// browser_mcp_process_descendants_linux_test.go covers descendant process fixtures.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// browserMCPFixtureDescendantFD is the boot child's pidfd of the descendant its fake CEF start left running; -1 before.
var browserMCPFixtureDescendantFD = -1

// browserMCPFakeProc writes a procfs that names each pid as a child of this
// process, as a procfs of another pid namespace can name unrelated local processes.
func browserMCPFakeProc(root string, pids ...int) error {
	for _, pid := range pids {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		stat := fmt.Sprintf("%d (fixture) S %d 0 0 0\n", pid, os.Getpid())
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// browserMCPFakeEngine replaces cef.Start: env runs the helper to its exit; every other scenario leaves a new-session descendant running.
func browserMCPFakeEngine(test, dir, scenario string) func(Gate) (headlessBrowser, browserMCPCompose) {
	return func(gate Gate) (headlessBrowser, browserMCPCompose) {
		start := func(context.Context, cef.Options) (headlessHost, error) {
			if scenario == "env" {
				// Env is not set: the helper inherits this process's environment as CEF's helpers do.
				helper := exec.Command(os.Args[0], "-test.run=^"+test+"$")
				helper.Env = append(os.Environ(), browserMCPProcessModeEnv+"=helper")
				if out, err := helper.CombinedOutput(); err != nil {
					return nil, fmt.Errorf("fixture helper: %v: %.512s", err, out)
				}
				return browserMCPFakeHost{descendant: -1}, nil
			}
			pid, pidfd, err := browserMCPFixtureDescendant(test)
			if err != nil {
				return nil, err
			}
			browserMCPFixtureDescendantFD = pidfd
			if scenario == "foreign-proc" { // the sibling is the supervisor's child, not this process's
				sibling, err := strconv.Atoi(os.Getenv(browserMCPSiblingEnv))
				if err != nil {
					return nil, fmt.Errorf("fixture: sibling pid: %w", err)
				}
				if err := browserMCPFakeProc(filepath.Join(dir, "proc"), sibling, pid); err != nil {
					return nil, fmt.Errorf("fixture: fake procfs: %w", err)
				}
			}
			if scenario == "start-error" {
				return nil, errors.New("fixture: the native start failed after a descendant started")
			}
			return browserMCPFakeHost{descendant: pidfd}, nil
		}
		compose := func(_ headlessHost, _ string, log *slog.Logger) (browserMCPWorker, error) {
			return browserMCPWorker{workers: &headlessBrowsers{log: log}}, nil
		}
		return headlessBrowser{gate: gate, start: start}, compose
	}
}

// browserMCPFixtureDescendant double-forks a lingering new-session descendant,
// reports its pid to the supervisor on fd 3, and returns its pid and pidfd once
// the supervisor has opened its pidfds and written go on fd 4.
func browserMCPFixtureDescendant(test string) (int, int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return -1, -1, err
	}
	defer r.Close()
	fork := browserMCPFixtureCommand(test, "fork", os.Environ())
	fork.ExtraFiles = []*os.File{w}
	err = fork.Start()
	w.Close()
	if err != nil {
		return -1, -1, fmt.Errorf("fixture: start the intermediate: %w", err)
	}
	pid, err := browserMCPReadPID(r, browserMCPRendezvous)
	if test == frontRetirementTest || err != nil {
		_ = fork.Process.Kill()
	}
	waitErr := fork.Wait()
	if err != nil {
		return -1, -1, err
	}
	if test == frontRetirementTest {
		if fork.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			return -1, -1, errors.New("fixture: intermediate was not killed")
		}
	} else if waitErr != nil {
		return -1, -1, fmt.Errorf("fixture: the intermediate: %w", waitErr)
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return -1, -1, fmt.Errorf("fixture: pidfd of the descendant: %w", err)
	}
	report := os.NewFile(3, "report")
	_, err = fmt.Fprintf(report, "%d\n", pid)
	report.Close()
	if err != nil {
		return -1, -1, fmt.Errorf("fixture: report the descendant: %w", err)
	}
	if err := unix.SetNonblock(4, true); err != nil {
		return -1, -1, err
	}
	proceed := os.NewFile(4, "go")
	defer proceed.Close()
	if err := proceed.SetReadDeadline(time.Now().Add(browserMCPRendezvous)); err != nil {
		return -1, -1, err
	}
	if _, err := bufio.NewReader(io.LimitReader(proceed, 8)).ReadString('\n'); err != nil {
		return -1, -1, fmt.Errorf("fixture: no go from the supervisor within %s: %w", browserMCPRendezvous, err)
	}
	return pid, pidfd, nil
}

// browserMCPFixtureFork starts the lingering descendant in a new session and exits without waiting for it.
func browserMCPFixtureFork(test string) int {
	ready := os.NewFile(3, "ready")
	linger := browserMCPFixtureCommand(test, "linger", os.Environ())
	linger.ExtraFiles = []*os.File{ready}
	linger.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := linger.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: start the descendant: %v\n", err)
		return 1
	}
	return 0
}

// browserMCPFixtureLinger writes its pid on fd 3 and then blocks in read(2) on a pipe whose write end it holds, so only a signal ends it.
func browserMCPFixtureLinger() {
	ready := os.NewFile(3, "ready")
	fmt.Fprintf(ready, "%d\n", os.Getpid())
	ready.Close()
	var block [2]int
	if err := unix.Pipe(block[:]); err == nil {
		var b [1]byte
		_, _ = unix.Read(block[0], b[:])
	}
	os.Exit(3)
}

// browserMCPReadPID reads one pid line of at most 32 bytes within bound.
func browserMCPReadPID(r *os.File, bound time.Duration) (int, error) {
	if err := r.SetReadDeadline(time.Now().Add(bound)); err != nil {
		return 0, err
	}
	line, err := bufio.NewReader(io.LimitReader(r, 32)).ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("fixture: no pid within %s: %w", bound, err)
	}
	return strconv.Atoi(strings.TrimSpace(line))
}

// browserMCPPidfdExited reports whether the pidfd's process has exited, without waiting.
func browserMCPPidfdExited(pidfd int) bool {
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}, 0)
	return err == nil && n > 0
}

// browserMCPSessionOf reads the session id from /proc/<pid>/stat: the fourth field after the command's last ')'.
func browserMCPSessionOf(pid int) int {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return 0
	}
	fields := strings.Fields(string(data)[end+1:])
	if len(fields) < 4 {
		return 0
	}
	sid, _ := strconv.Atoi(fields[3])
	return sid
}

// browserMCPLinger starts a lingering process as this process's child and returns its pidfd once it has reported its pid.
func browserMCPLinger(test string, env []string) (*exec.Cmd, int, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, -1, err
	}
	defer r.Close()
	cmd := browserMCPFixtureCommand(test, "linger", env)
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return nil, -1, err
	}
	if _, err := browserMCPReadPID(r, browserMCPRendezvous); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, -1, err
	}
	pidfd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	return cmd, pidfd, err
}
