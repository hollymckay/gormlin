//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jeffpierce/gormlin/internal/browser/mcpbound"
	"github.com/jeffpierce/gormlin/internal/browser/mcplaunch"
)

func init() { browserEntry = browserLinuxEntry; browserFront = serveBrowserFront }

// browserMCPSelfUID is the account a profile's peer must differ from; only a test replaces it.
var browserMCPSelfUID = os.Getuid

// accountHome is a variable so a test's child keeps the engine slots under its own home.
var accountHome = func(uid int) (string, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

func browserLinuxEntry(stdout, stderr io.Writer) (int, bool) {
	args := os.Args[1:]
	if len(args) == 0 {
		return 0, false
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "--browser-mcp-forget=") {
			return browserMCPForget(args, stdout, stderr), true
		}
	}
	for i, arg := range args {
		if path, ok := strings.CutPrefix(arg, "--browser-mcp-connect="); ok {
			if len(args) != 1 {
				return exitUsage, true
			}
			return browserMCPConnect(path, os.Stdin, stdout, stderr), true
		}
		switch arg {
		case "--browser-mcp-status":
			if len(args) != 1 {
				return exitUsage, true
			}
			if err := mcpbound.Status(accountHome, time.Now(), stdout); err != nil {
				fmt.Fprintln(stderr, err)
				return exitFailure, true
			}
			return exitOK, true
		case "--browser-mcp-engine":
			end, err := mcpbound.Accept(accountHome)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return exitUsage, true
			}
			admittedEngine = true
			os.Args = append(os.Args[:i+1], args[i+1:]...)
			code := runHost(stdout, stderr)
			end(code == exitOK)
			return code, true
		}
	}
	if mcplaunch.BrowserMCPArgument(args) {
		return mcplaunch.Guard(args, func() (os.FileInfo, error) { return os.Stat(".") }, os.Stat, stderr, func() int {
			return run(args, stdout, stderr, Gate{}, nil)
		}), true
	}
	return 0, false
}
func ownBrowserFrontChildren(f *mcpbound.Front) error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("browser MCP: become the child subreaper before engine start: %w", err)
	}
	f.Reap = func() error {
		return drainBrowserMCPChildren(time.Now().Add(browserMCPDrainTimeout), slog.Default(), "browser-mcp-front", "shutdown_unconfirmed")
	}
	return nil
}

func serveBrowserFront(args []string, profile string, outside bool, stdout, stderr io.Writer) int {
	if profile != "" {
		if err := checkBrowserMCPPeer(os.Stdin, browserMCPSelfUID(), outside); err != nil {
			fmt.Fprintln(stderr, err)
			return exitFailure
		}
	}
	in, release := browserMCPStopInput(os.Stdin)
	defer release()
	f := mcpbound.Front{Home: accountHome, Now: time.Now, After: func(d time.Duration) (<-chan time.Time, func()) {
		timer := time.NewTimer(d)
		return timer.C, func() { timer.Stop() }
	}, Command: func() *exec.Cmd {
		cmd := exec.Command("/proc/self/exe", append([]string{"--browser-mcp-engine"}, args...)...)
		cmd.Stderr = stderr
		return cmd
	}, Local: func(line []byte) []byte {
		reply := (&browserMCPServer{bound: profile != ""}).handle(context.Background(), nil, line, nil)
		if reply == nil {
			return nil
		}
		b, _ := json.Marshal(reply)
		return b
	}}
	if err := ownBrowserFrontChildren(&f); err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	if err := f.Run(in, stdout); err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	return exitOK
}
