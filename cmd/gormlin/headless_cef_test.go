//go:build linux

package main

import (
	"slices"
	"testing"
)

// The browser MCP host needs headless ozone before CEF initializes on a machine without a display server.
func TestStartHeadlessHostOnTheHeadlessOzonePlatform(t *testing.T) {
	host := &fakeHeadlessHost{}
	run := startHeadlessRun(t, headlessFixture{start: startedHost(host)})
	if err := run.result(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ozone-platform=headless"}; !slices.Equal(run.options.PreInitSwitches, want) {
		t.Fatalf("pre-init switches %q, want %q", run.options.PreInitSwitches, want)
	}
	if !run.options.StarterOwnsShutdown {
		t.Fatal("the host is not started as its starter's to shut down: the main-thread loop would start a second shutdown at exit")
	}
	run.shutDownOnce(host)
}
