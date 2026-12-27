//go:build linux

package main

// browser_mcp_process_linux_test.go covers worker retirement.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	"github.com/jeffpierce/gormlin/internal/browser/mcpbound"
)

const frontRetirementTest = "TestBrowserMCPFrontRetirement"

// Class 5: the front allows all stop phases and reaps descendants even if the engine is killed.
func TestBrowserMCPFrontRetirement(t *testing.T) {
	browserMCPProcessFixture(frontRetirementTest)
	need := 2*browserMCPSettleTimeout + browserMCPSettleTimeout + headlessHostStopTimeout + browserMCPDrainTimeout
	if need > mcpbound.StopBudget {
		t.Fatalf("stop phases %s exceed budget %s", need, mcpbound.StopBudget)
	}
	dir := t.TempDir()
	cmd := browserMCPFixtureCommand(frontRetirementTest, "supervise:front", browserMCPChildEnv(dir, nil))
	output := browserMCPRunChild(t, cmd, browserMCPRendezvous)
	var got browserMCPSupervision
	if err := browserMCPReadJSON(filepath.Join(dir, "result.json"), &got); err != nil || got.Fixture != "" || got.Cleanup != "" {
		t.Fatalf("supervisor: %v %s %s %s", err, got.Fixture, got.Cleanup, browserMCPTail(output))
	}
	if !got.Exited || got.Code != 0 || !got.DescendantExited || !got.SiblingAlive {
		t.Fatalf("front retirement failed: %s", browserMCPTail(got.Stderr))
	}
}

// A Linux browser-MCP run starts CEF with the session bus disabled
// whatever the caller set, so no helper can autolaunch a bus daemon that
// outlives the run or reach the caller's bus; windowed and plain headless runs
// keep the environment they were given.
func TestBrowserMCPProcessEnvironment(t *testing.T) {
	browserMCPProcessFixture("TestBrowserMCPProcessEnvironment")
	caller := browserMCPCallerBus
	for _, c := range []struct {
		name, route string
		bus         *string
		marker      string
	}{
		{"browser-MCP run, caller bus absent", "mcp", nil, ""},
		{"browser-MCP run, caller bus set", "mcp", &caller, ""},
		{"plain headless run, caller bus set", "plain", &caller, "stage=exit code=0"},
		{"windowed launch, caller bus absent", "windowed", nil, "stage=cef-gate"},
	} {
		dir := t.TempDir()
		cmd := browserMCPFixtureCommand("TestBrowserMCPProcessEnvironment", "boot:"+c.route+":env", browserMCPChildEnv(dir, c.bus))
		output := browserMCPRunChild(t, cmd, 2*headlessRootReplyBound)
		var after, helper browserMCPEnvironment
		if err := browserMCPReadJSON(filepath.Join(dir, "boot.json"), &after); err != nil {
			t.Errorf("%s: no boot outcome (%v); output tail: %s", c.name, err, browserMCPTail(output))
			continue
		}
		helperErr := browserMCPReadJSON(filepath.Join(dir, "helper.json"), &helper)
		if c.route == "mcp" {
			want := browserMCPEnvironment{Bus: browserMCPBusDisabled, BusSet: true, Fixture: browserMCPFixtureValue}
			if helperErr != nil || helper != want {
				t.Errorf("%s: CEF's helper saw %+v (%v), want %+v", c.name, helper, helperErr, want)
			}
			if want.Code, want.Subreaper = exitOK, 1; after != want {
				t.Errorf("%s: the boot process after its run is %+v, want %+v; output tail: %s", c.name, after, want, browserMCPTail(output))
			}
			continue
		}
		want := browserMCPEnvironment{Code: after.Code, Fixture: browserMCPFixtureValue}
		if c.bus != nil {
			want.Bus, want.BusSet = *c.bus, true
		}
		if c.route == "plain" && strings.Contains(output, "stage=headless-browser-host") {
			t.Errorf("%s: unexpected browser host receipt", c.name)
		}
		if after != want || helperErr == nil || !strings.Contains(output, c.marker) {
			t.Errorf("%s: the boot process after its run is %+v, helper ran %v, route marker %q seen %v; want %+v, no helper, the marker",
				c.name, after, helperErr == nil, c.marker, strings.Contains(output, c.marker), want)
		}
	}
}

// Callers see a clean serve exit or the bare compose deadline, and either exit shuts down the host once.
func browserMCPDeadline(t *testing.T, composeErr error) {
	t.Helper()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		log, _ := testBootLog()
		var stops atomic.Int32
		browser := headlessBrowser{start: func(context.Context, cef.Options) (headlessHost, error) {
			return browserMCPFakeHost{descendant: -1, stops: &stops}, nil
		}}
		compose := func(headlessHost, string, *slog.Logger) (browserMCPWorker, error) {
			return browserMCPWorker{workers: &headlessBrowsers{log: log}}, composeErr
		}
		// Keep stdin open past the virtual deadline so EOF cannot end serve first.
		in, writer := io.Pipe()
		defer writer.Close()
		bound := time.AfterFunc(browserMCPRendezvous, func() { writer.CloseWithError(errors.New("serve ignored deadline")) })
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := runBrowserMCP(ctx, browser, dir, in, io.Discard, log, compose, func() {})
		if !bound.Stop() {
			t.Fatal("runBrowserMCP did not return with stdin open")
		}
		if composeErr == nil && ctx.Err() != context.DeadlineExceeded {
			t.Fatal("serve returned before the deadline")
		}
		if err != composeErr || stops.Load() != 1 {
			t.Fatalf("runBrowserMCP = %T %v, shutdowns = %d; want %T %v and one shutdown", err, err, stops.Load(), composeErr, composeErr)
		}
	})
}

// A CEF descendant that double-forks into its own session
// and outlives the native stop is killed and reaped by the browser-MCP process
// before the private root is removed, on a clean run and on a failed start; a
// drain that cannot confirm, or whose deadline passes before it confirms, fails
// the run and keeps the root; a process the run does not own is never touched,
// even when a foreign procfs names it as the run's child.
func TestBrowserMCPProcessRetirement(t *testing.T) {
	browserMCPProcessFixture("TestBrowserMCPProcessRetirement")
	for _, c := range []struct {
		scenario string
		clean    bool // the run succeeds and, for a supervised process, answers before its input ends
		drained  bool // the descendant is reaped and the root removed
	}{
		{"owned", true, true},
		{"start-error", false, true},
		{"drain-error", true, false},
		{"foreign-proc", true, true},
		{"expire", true, false},
		{"serve deadline", true, false},
		{"compose deadline", false, false},
	} {
		switch c.scenario {
		case "serve deadline", "compose deadline":
			t.Run(c.scenario, func(t *testing.T) {
				var composeErr error
				if !c.clean {
					composeErr = context.DeadlineExceeded
				}
				browserMCPDeadline(t, composeErr)
			})
			continue
		}
		dir := t.TempDir()
		cmd := browserMCPFixtureCommand("TestBrowserMCPProcessRetirement", "supervise:"+c.scenario, browserMCPChildEnv(dir, nil))
		output := browserMCPRunChild(t, cmd, 4*headlessRootReplyBound)
		var got browserMCPSupervision
		if err := browserMCPReadJSON(filepath.Join(dir, "result.json"), &got); err != nil || got.Fixture != "" || got.Cleanup != "" {
			t.Errorf("%s: supervisor result %v, fixture %q, cleanup %q; output tail: %s", c.scenario, err, got.Fixture, got.Cleanup, browserMCPTail(output))
			continue
		}
		tail := browserMCPTail(got.Stderr)
		if got.DescendantSession == got.BootSession || got.DescendantSession == 0 || !got.SiblingAlive || !got.Exited {
			t.Errorf("%s: descendant session %d vs boot %d, sibling alive %v, boot exited %v; want a new session, the sibling untouched, an exit",
				c.scenario, got.DescendantSession, got.BootSession, got.SiblingAlive, got.Exited)
		}
		if c.clean && (!got.Answered || !strings.Contains(got.Stderr, "native_stop=returned descendant_alive=true")) {
			t.Errorf("%s: answered %v, native stop with the descendant alive seen %v; want both; stderr tail: %s",
				c.scenario, got.Answered, strings.Contains(got.Stderr, "native_stop=returned descendant_alive=true"), tail)
		}
		drained := strings.Index(got.Stderr, "stage=browser-mcp-process status=drained")
		removed := strings.Index(got.Stderr, "stage=headless-root status=removed")
		reapedHere := false
		if drained >= 0 {
			_, pids, _ := strings.Cut(got.Stderr[drained:], "reaped_pids=")
			if fields := strings.Fields(pids); len(fields) > 0 {
				for _, pid := range strings.Split(strings.Trim(fields[0], `"`), ",") {
					reapedHere = reapedHere || pid == strconv.Itoa(got.Descendant)
				}
			}
		}
		if c.drained {
			if (got.Code == exitOK) != c.clean || !got.DescendantExited || !reapedHere || removed < drained || got.RootKept {
				t.Errorf("%s: exit %d, descendant exited %v, reaped by the run %v, drain receipt at %d, root removal at %d, root kept %v; "+
					"want the descendant killed and reaped before the root is removed; stderr tail: %s",
					c.scenario, got.Code, got.DescendantExited, reapedHere, drained, removed, got.RootKept, tail)
			}
			continue
		}
		killed := c.scenario == "expire" // the deadline passes only once the descendant is reaped
		if got.Code == exitOK || !strings.Contains(got.Stderr, "browser MCP: drain the process's children") || !got.RootKept || removed >= 0 ||
			drained >= 0 || got.DescendantExited != killed {
			t.Errorf("%s: exit %d, drain failure named %v, root kept %v, removal receipt at %d, drain receipt at %d, descendant exited %v (want %v); "+
				"want a failed run that keeps its root; stderr tail: %s",
				c.scenario, got.Code, strings.Contains(got.Stderr, "browser MCP: drain the process's children"), got.RootKept, removed, drained,
				got.DescendantExited, killed, tail)
		}
	}
}
