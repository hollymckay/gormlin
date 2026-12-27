package main

// headless_root_test.go covers per-process roots.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Two browser-MCP processes on one state root both boot and
// answer, because an MCP client may start one per connected location and a refused
// process leaves that location with no browser at all.
func TestHeadlessRootPerProcess(t *testing.T) {
	if state := os.Getenv(headlessRootChildEnv); state != "" {
		gate := Gate{ReleaseDir: filepath.Join(state, "no-cef"), EngineMissing: true, Reason: "fixture: no CEF library"}
		// A CPU profile from boot that outlasts the run holds a file under the root open until the root is released.
		os.Exit(boot(cliFlags{noWindow: true, browserMCP: true, dataRoot: state, exitAfterSeconds: -1,
			cpuProfileSet: true, cpuProfileSeconds: 3600}, os.Stdout, os.Stderr, gate, nil))
	}
	scratch := t.TempDir()
	state := filepath.Join(scratch, "state")
	children := [2]*headlessRootChild{}
	// Started back to back before either is read, so both boots overlap.
	for i := range children {
		children[i] = startHeadlessRootChild(t, state, filepath.Join(scratch, fmt.Sprintf("home-%d", i)))
	}
	requests := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	for i, child := range children {
		if _, err := io.WriteString(child.stdin, requests); err != nil {
			t.Errorf("child %d: write requests: %v", i, err)
		}
	}
	// Every child's outcome is read before any verdict, so a refusal names which child lost and what the other did.
	by := time.Now().Add(headlessRootReplyBound)
	outcomes, failed := make([]string, len(children)), false
	for i, child := range children {
		outcomes[i] = child.answers(by)
		failed = failed || outcomes[i] != ""
	}
	if failed {
		for i, outcome := range outcomes {
			if outcome == "" {
				outcome = "answered initialize and tools/list"
			}
			t.Errorf("child %d (pid %d): %s", i, children[i].cmd.Process.Pid, outcome)
		}
		t.FailNow()
	}
	// Both are running with stdin open: each owns a distinct 0700 root and nothing else is written to the shared root.
	assertOnlyHeadlessDir(t, state)
	roots := map[int]string{}
	entries, err := os.ReadDir(filepath.Join(state, "headless"))
	if err != nil {
		t.Fatalf("read headless parent: %v", err)
	}
	for _, entry := range entries {
		match := headlessRootName.FindStringSubmatch(entry.Name())
		info, statErr := os.Lstat(filepath.Join(state, "headless", entry.Name()))
		if match == nil || statErr != nil || !info.IsDir() {
			t.Fatalf("headless parent holds %q (%v), want only <pid>-<16 hex> directories", entry.Name(), statErr)
		}
		assertPrivateMode(t, filepath.Join(state, "headless", entry.Name()))
		pid, _ := strconv.Atoi(match[1])
		roots[pid] = filepath.Join(state, "headless", entry.Name())
	}
	for i, child := range children {
		if _, ok := roots[child.cmd.Process.Pid]; !ok || len(roots) != 2 {
			t.Fatalf("child %d (pid %d) has no root of its own among %v", i, child.cmd.Process.Pid, roots)
		}
	}
	for i, child := range children {
		_ = child.stdin.Close()
		select {
		case <-child.done:
			if child.waitErr != nil {
				t.Fatalf("child %d exited %v after stdin EOF; stderr tail: %s", i, child.waitErr, child.headlessRootRefusal())
			}
		case <-time.After(headlessRootReplyBound):
			t.Fatalf("child %d did not exit within %s of stdin EOF", i, headlessRootReplyBound)
		}
		if _, err := os.Lstat(roots[child.cmd.Process.Pid]); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("child %d left its root after a confirmed shutdown: %v", i, err)
		}
		stderr := child.stderr.String()
		stopped, removed := profileStopReceipt.FindStringIndex(stderr), strings.Index(stderr, "stage=headless-root status=removed")
		if stopped == nil || removed < 0 || stopped[0] > removed {
			t.Fatalf("child %d: CPU profile stop receipt at %v, root removal receipt at %d; want the profile closed before the root is removed", i, stopped, removed)
		}
	}
	assertOnlyHeadlessDir(t, state)
}

// assertOnlyHeadlessDir requires that the shared root holds the 0700 headless parent and nothing else.
func assertOnlyHeadlessDir(t *testing.T, state string) {
	t.Helper()
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 1 || entries[0].Name() != "headless" {
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("shared root holds %v (%v), want only headless", names, err)
	}
	info, err := os.Lstat(filepath.Join(state, "headless"))
	if err != nil || !info.IsDir() {
		t.Fatalf("headless parent is not a directory: %v", err)
	}
	assertPrivateMode(t, filepath.Join(state, "headless"))
}

// assertPrivateMode requires owner-only access on every OS: mode 0700, or on Windows a protected owner-only DACL.
func assertPrivateMode(t *testing.T, path string) {
	t.Helper()
	if err := verifyHeadlessDirPrivate(path); err != nil {
		t.Fatalf("%s is not private: %v", filepath.Base(path), err)
	}
}
