package main

import (
	"testing"
)

const chromiumStderr = `[71328:34008:1102/013932.070:ERROR:chrome\browser\extensions\external_registry_loader_win.cc:147] Missing value path for key Software\Google\Chrome\Extensions\x.` + "\n"

// Chromium logs to the same redirected stderr; those lines alone must not
// report a crash on the next boot (seen in every fh49 run's stderr).
func TestChromiumStderrAloneIsNotACrash(t *testing.T) {
	if got := summarizeCrashOutput(crashHeaderPrefix + " pid=1\n" + chromiumStderr); got.crashed {
		t.Fatalf("Chromium log lines were reported as a crash: %+v", got)
	}
}
