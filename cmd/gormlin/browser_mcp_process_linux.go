//go:build linux

package main

// browser_mcp_process_linux.go -- the Linux `--no-window --browser-mcp` process
// owns CEF's environment and every process CEF leaves behind.
//
//   * Before CEF starts, the session bus address is `disabled:`, so libdbus in
//     CEF and in every helper it starts can neither autolaunch a bus daemon nor
//     reach the caller's bus.
//   * The process is the child subreaper, so a descendant that double-forks or
//     changes session is reparented here, not to init, and is killed and reaped
//     before shutdown is confirmed and the private root removed.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// browserMCPBusKey is libdbus's session bus variable; `disabled:` is the address libdbus refuses to connect to or autolaunch.
	browserMCPBusKey      = "DBUS_SESSION_BUS_ADDRESS"
	browserMCPBusDisabled = "disabled:"
	// browserMCPProcScanLimit bounds the /proc entries one discovery pass reads; a larger table fails the drain unconfirmed.
	browserMCPProcScanLimit = 1 << 16
	// browserMCPChildBatch bounds the children one pass kills before the set is probed again.
	browserMCPChildBatch = 256
	// browserMCPStatLimit bounds one /proc/<pid>/stat read; a longer one is not parsed.
	browserMCPStatLimit = 4 << 10
	// browserMCPReapedReported bounds the reaped pids the drain receipt names; the count covers the rest.
	browserMCPReapedReported = 64
)

var (
	// browserMCPDrainTimeout is the one deadline for killing and reaping every child after the host's stop attempt.
	browserMCPDrainTimeout = 5 * time.Second
	// browserMCPNow is the drain's clock; a test replaces it to expire the deadline at a chosen step, which no real fault does on demand.
	browserMCPNow = time.Now
	// browserMCPProcRoot is the procfs the drain discovers children in; a test points it at a fake one, as a procfs of another pid namespace would name unrelated processes.
	browserMCPProcRoot = "/proc"
)

// browserMCPExpired is the drain's one deadline check: past the deadline nothing more is signalled or confirmed.
func browserMCPExpired(deadline time.Time) error {
	if browserMCPNow().Before(deadline) {
		return nil
	}
	return fmt.Errorf("the %s deadline expired before the children were confirmed gone", browserMCPDrainTimeout)
}

func init() { browserMCPProcess = ownBrowserMCPProcess }

// ownBrowserMCPProcess sets the bus address for the whole process, kept through
// exit, and makes it the child subreaper. os.Setenv reaches C's environment
// through cgo's setenv, which libdbus in CEF and Chromium's helper launches read.
func ownBrowserMCPProcess(log *slog.Logger) (func() error, error) {
	if err := os.Setenv(browserMCPBusKey, browserMCPBusDisabled); err != nil {
		return nil, fmt.Errorf("browser MCP: set %s before CEF starts: %w", browserMCPBusKey, err)
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return nil, fmt.Errorf("browser MCP: become the child subreaper before CEF starts: %w", err)
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "browser-mcp-process", "status", "owned",
		"session_bus", browserMCPBusDisabled, "child_subreaper", true)
	return func() error {
		return drainBrowserMCPChildren(time.Now().Add(browserMCPDrainTimeout), log, "browser-mcp-process", "shutdown_unconfirmed_and_private_root_kept")
	}, nil
}

// drainBrowserMCPChildren kills and reaps every child, direct or adopted, and
// repeats as killed parents expose deeper descendants. Only ECHILD from a
// waitid over every child of every thread proves none is left; an empty /proc
// pass does not. Expiry, permission and a missing primitive are errors, and the
// deadline is checked after every probe, so an ECHILD read past it confirms nothing.
func drainBrowserMCPChildren(deadline time.Time, log *slog.Logger, stage, effect string) error {
	self := os.Getpid()
	var reaped []string
	count := 0
	fail := func(err error) error {
		err = fmt.Errorf("browser MCP: drain the process's children: %w", err)
		log.Warn("browser MCP children not drained", "module", "cli", "receipt", true, "stage", stage,
			"status", "unconfirmed", "reaped", count, "effect", effect, "error", err.Error())
		return err
	}
	for {
		empty, err := browserMCPNoChildren()
		if err == nil {
			err = browserMCPExpired(deadline)
		}
		if err != nil {
			return fail(err)
		}
		if empty {
			log.Info("shutdown receipt", "module", "cli", "receipt", true, "stage", stage, "status", "drained",
				"reaped", count, "reaped_pids", strings.Join(reaped, ","))
			return nil
		}
		pids, err := browserMCPChildPIDs(self, deadline)
		if err != nil {
			return fail(err)
		}
		progress := false
		for _, pid := range pids {
			done, err := reapBrowserMCPChild(pid, deadline)
			if err != nil {
				return fail(err)
			}
			if done {
				progress, count = true, count+1
				if len(reaped) < browserMCPReapedReported {
					reaped = append(reaped, strconv.Itoa(pid))
				}
			}
		}
		if !progress { // waitid reports a child that procfs does not show, or shows only under numbers that are not this process's children
			return fail(fmt.Errorf("a child of this process is not discoverable in %s", browserMCPProcRoot))
		}
	}
}

// browserMCPNoChildren probes without reaping (WNOWAIT, WNOHANG) over all child types (__WALL) of every thread.
func browserMCPNoChildren() (bool, error) {
	for range 8 { // WNOHANG never blocks, so EINTR is rare; a run of them is an error
		var info unix.Siginfo
		err := unix.Waitid(unix.P_ALL, 0, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.ECHILD):
			return true, nil
		case err != nil:
			return false, fmt.Errorf("probe children: %w", err)
		}
		return false, nil
	}
	return false, errors.New("probe children: interrupted 8 times")
}

// browserMCPIsChild asks the kernel whether the pidfd's process is a child of
// this process: waitid answers ECHILD for any other process, and WNOWAIT with
// WNOHANG neither reaps nor blocks.
func browserMCPIsChild(fd int) (bool, error) {
	for range 8 { // WNOHANG never blocks, so EINTR is rare; a run of them is an error
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.ECHILD):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("check a candidate child through its pidfd: %w", err)
		}
		return true, nil
	}
	return false, errors.New("check a candidate child: interrupted 8 times")
}

// browserMCPChildPIDs lists up to browserMCPChildBatch candidates whose procfs parent is self, reading at most
// browserMCPProcScanLimit entries and stopping at the deadline; a candidate is only a number until the kernel confirms it.
func browserMCPChildPIDs(self int, deadline time.Time) ([]int, error) {
	dir, err := os.Open(browserMCPProcRoot)
	if err != nil {
		return nil, fmt.Errorf("discover children: %w", err)
	}
	defer dir.Close()
	var pids []int
	for seen := 0; ; {
		if err := browserMCPExpired(deadline); err != nil {
			return nil, fmt.Errorf("discover children: %w", err)
		}
		names, readErr := dir.Readdirnames(1024)
		for _, name := range names {
			if seen++; seen > browserMCPProcScanLimit {
				return nil, fmt.Errorf("discover children: /proc holds more than %d entries", browserMCPProcScanLimit)
			}
			pid, err := strconv.Atoi(name)
			if err != nil || pid <= 0 {
				continue
			}
			if ppid, ok := browserMCPParent(pid); ok && ppid == self {
				if pids = append(pids, pid); len(pids) == browserMCPChildBatch {
					return pids, nil
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			return pids, nil
		}
		if readErr != nil {
			return nil, fmt.Errorf("discover children: %w", readErr)
		}
	}
}

// browserMCPParent reads the parent pid from /proc/<pid>/stat: the second field after the command's last ')'.
func browserMCPParent(pid int) (int, bool) {
	f, err := os.Open(browserMCPProcRoot + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	buf := make([]byte, browserMCPStatLimit)
	n, err := io.ReadFull(f, buf)
	if err == nil || (!errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF)) {
		return 0, false // a full buffer may be cut, and any other error is no answer
	}
	stat := buf[:n]
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

// reapBrowserMCPChild kills and reaps one child through a pidfd, reporting false
// when the pidfd's process is not this process's child. The kernel, not procfs,
// decides parenthood: a child is reaped only here, so while waitid on its pidfd
// succeeds it stays this process's child, and a pidfd whose process died first
// or belongs to another parent takes no signal and no wait.
func reapBrowserMCPChild(pid int, deadline time.Time) (bool, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open a pidfd for child %d: %w", pid, err)
	}
	defer unix.Close(fd)
	child, err := browserMCPIsChild(fd)
	if err != nil || !child {
		return false, err
	}
	if err := browserMCPExpired(deadline); err != nil {
		return false, err
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return false, fmt.Errorf("kill child %d through its pidfd: %w", pid, err)
	}
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WALL, nil)
		switch {
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.ECHILD):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("reap child %d through its pidfd: %w", pid, err)
		case info.Signo != 0: // waitid(2): Linux zeroes si_signo when WNOHANG finds the child not yet exited
			return true, nil
		}
		remaining := deadline.Sub(browserMCPNow())
		if remaining <= 0 {
			return false, fmt.Errorf("child %d is alive after SIGKILL at the %s deadline", pid, browserMCPDrainTimeout)
		}
		// pidfd_open(2): the pidfd polls readable once the process exits.
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, int((remaining+time.Millisecond-1)/time.Millisecond)); err != nil && !errors.Is(err, unix.EINTR) {
			return false, fmt.Errorf("wait for child %d to exit: %w", pid, err)
		}
	}
}
