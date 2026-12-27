//go:build linux

package main

// browser_mcp_process_supervision_linux_test.go covers process supervision fixtures.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// browserMCPSupervision is the product outcome the supervisor records before it cleans up.
type browserMCPSupervision struct {
	Fixture           string // a fixture failure that kept the outcome from being recorded
	Answered          bool
	Exited            bool
	Code              int
	BootPID           int
	Descendant        int
	BootSession       int
	DescendantSession int
	DescendantExited  bool // at the boot child's exit
	SiblingAlive      bool // at the boot child's exit
	RootKept          bool
	Stderr            string
	Cleanup           string // a leftover the supervisor could not reap
}

// browserMCPFixtureSupervise is the fixture's subreaper: it runs one boot child
// beside an independently owned sibling, records the outcome, and only then
// kills and reaps whatever is left, so no fixture process outlives the test.
func browserMCPFixtureSupervise(test, dir, scenario string) int {
	var out browserMCPSupervision
	var pidfds []int
	defer func() {
		if err := browserMCPWriteJSON(filepath.Join(dir, "result.json"), out); err != nil {
			fmt.Fprintf(os.Stderr, "fixture: write result.json: %v\n", err)
		}
	}()
	defer func() { out.Cleanup = browserMCPReapLeftovers(pidfds) }()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		out.Fixture = fmt.Sprintf("supervisor subreaper: %v", err)
		return 0
	}
	env := os.Environ()
	siblingCmd, sibling, err := browserMCPLinger(test, env)
	if err != nil {
		out.Fixture = fmt.Sprintf("sibling: %v", err)
		return 0
	}
	pidfds = append(pidfds, sibling)
	env = append(env, browserMCPSiblingEnv+"="+strconv.Itoa(siblingCmd.Process.Pid))
	report, reportW, err := os.Pipe()
	if err != nil {
		out.Fixture = err.Error()
		return 0
	}
	proceedR, proceedW, err := os.Pipe()
	if err != nil {
		out.Fixture = err.Error()
		return 0
	}
	child := browserMCPFixtureCommand(test, "boot:mcp:"+scenario, env)
	child.ExtraFiles = []*os.File{reportW, proceedR}
	stdin, err1 := child.StdinPipe()
	stdout, err2 := child.StdoutPipe()
	stderr := &lockedBuffer{}
	child.Stderr = stderr
	if err := errors.Join(err1, err2, child.Start()); err != nil {
		out.Fixture = fmt.Sprintf("start the boot child: %v", err)
		return 0
	}
	reportW.Close()
	proceedR.Close()
	out.BootPID = child.Process.Pid
	bootFD, err := unix.PidfdOpen(out.BootPID, 0)
	if err == nil {
		pidfds = append(pidfds, bootFD)
	}
	lines, done := make(chan string, 8), make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20) // one reply line is at most 1 MiB here
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			default: // replies past the two read are not needed
			}
		}
	}()
	waited := make(chan struct{})
	go func() { <-done; _ = child.Wait(); close(waited) }()
	defer func() { // a boot child still running at the bound is killed after the outcome is recorded; the leftover reap below takes it if its pipes outlive this bound
		select {
		case <-waited:
		default:
			_ = child.Process.Kill()
			select {
			case <-waited:
			case <-time.After(browserMCPRendezvous):
			}
		}
	}()
	pid, err := browserMCPReadPID(report, headlessRootReplyBound)
	if err != nil {
		out.Fixture = fmt.Sprintf("descendant pid: %v; stderr tail: %s", err, browserMCPTail(stderr.String()))
		return 0
	}
	out.Descendant = pid
	descendant, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		out.Fixture = fmt.Sprintf("pidfd of the descendant: %v", err)
		return 0
	}
	pidfds = append(pidfds, descendant)
	out.BootSession, out.DescendantSession = browserMCPSessionOf(out.BootPID), browserMCPSessionOf(pid)
	_, err = io.WriteString(proceedW, "go\n")
	proceedW.Close()
	if err != nil {
		out.Fixture = fmt.Sprintf("go: %v", err)
		return 0
	}
	if scenario != "start-error" && scenario != "front" {
		requests := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
		_, _ = io.WriteString(stdin, requests)
		bound, replies := time.After(headlessRootReplyBound), 0
		for replies < 2 {
			select {
			case <-lines:
				replies++
				continue
			case <-bound:
			}
			break
		}
		out.Answered = replies == 2
	}
	_ = stdin.Close()
	select {
	case <-waited:
		out.Exited, out.Code = true, child.ProcessState.ExitCode()
	case <-time.After(headlessRootReplyBound):
	}
	out.DescendantExited, out.SiblingAlive = browserMCPPidfdExited(descendant), !browserMCPPidfdExited(sibling)
	roots, _ := filepath.Glob(filepath.Join(dir, "state", "headless", strconv.Itoa(out.BootPID)+"-*"))
	out.RootKept = len(roots) > 0
	out.Stderr = stderr.String()
	if len(out.Stderr) > browserMCPStderrLimit {
		out.Stderr = out.Stderr[len(out.Stderr)-browserMCPStderrLimit:]
	}
	return 0
}

// browserMCPReapLeftovers kills each pidfd's process, then kills and reaps every
// child the supervisor has, reported or adopted, until ECHILD; "" means none is left.
// It uses the drain's per-child primitives, not drainBrowserMCPChildren, so a red
// control that guts the drain still leaves no fixture process behind.
func browserMCPReapLeftovers(pidfds []int) string {
	deadline := time.Now().Add(browserMCPRendezvous)
	for _, fd := range pidfds {
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		_ = unix.Close(fd)
	}
	for self := os.Getpid(); ; {
		empty, err := browserMCPNoChildren()
		switch {
		case err != nil:
			return err.Error()
		case empty:
			return ""
		case !time.Now().Before(deadline):
			return "fixture processes remain after " + browserMCPRendezvous.String()
		}
		pids, err := browserMCPChildPIDs(self, deadline)
		if err != nil {
			return err.Error()
		}
		progress := false
		for _, pid := range pids {
			done, err := reapBrowserMCPChild(pid, deadline)
			if err != nil {
				return err.Error()
			}
			progress = progress || done
		}
		if !progress {
			return "a child of the supervisor is not discoverable in /proc"
		}
	}
}

func browserMCPTail(text string) string {
	const limit = 512
	if len(text) <= limit {
		return text
	}
	// Keep the cause when a long stack trace pushes it out of the tail.
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, "panic:") {
			return line[:min(len(line), limit)]
		}
	}
	return text[len(text)-limit:]
}

// browserMCPRunChild runs one re-executed role to its exit in its own process group, bounded by bound.
func browserMCPRunChild(t *testing.T, cmd *exec.Cmd, bound time.Duration) string {
	t.Helper()
	output := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", cmd.Env[len(cmd.Env)-1], err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case <-waited:
	case <-time.After(bound):
		_ = cmd.Process.Kill()
		<-waited
		t.Fatalf("%s did not exit within %s; output tail: %s", cmd.Env[len(cmd.Env)-1], bound, browserMCPTail(output.String()))
	}
	return output.String()
}
