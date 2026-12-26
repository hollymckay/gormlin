package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

const cefChildExitEnv = "GORMLIN_TEST_CEF_CHILD_EXIT"

// Captured from the 2026-12-07 macOS witness (dist 0.1.1760+d4ba2e04, a
// helper run by hand with GORMLIN_CEF_DIR=/nonexistent): the child wrote
// CEF_SANDBOX|child|outcome=refused|cause=child_bootstrap_failed|
// stage=engine_preflight to stderr and its --log-file, and exited 70 instead
// of starting the app. A Linux child fails in the native entry before this
// body runs (2026-12-26: it exited 1 and wrote nothing to --log-file).
func TestExitFailedCEFChildWritesReceiptAndExits(t *testing.T) {
	if os.Getenv(cefChildExitEnv) == "1" {
		os.Exit(*exitFailedCEFChild("engine_preflight", errors.New("stat /nonexistent/framework: no such file\nsecond line")))
		t.Fatal("exitFailedCEFChild returned")
	}
	logPath := filepath.Join(t.TempDir(), "cef.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestExitFailedCEFChildWritesReceiptAndExits$",
		"--", "--type=renderer", "--log-file="+logPath)
	cmd.Env = append(os.Environ(), cefChildExitEnv+"=1", "GORMLIN_CEF_DIR=/nonexistent/framework")
	stderr, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != cef.HelperExitBootstrapFailed {
		t.Fatalf("child exit = %v, want status %d; output:\n%s", err, cef.HelperExitBootstrapFailed, stderr)
	}
	want := "CEF_SANDBOX|child|outcome=refused|cause=child_bootstrap_failed|stage="
	if !strings.Contains(string(stderr), want) {
		t.Fatalf("stderr lacks the receipt %q:\n%s", want, stderr)
	}
	logged, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("receipt never reached --log-file: %v", readErr)
	}
	line := string(logged)
	if !strings.HasPrefix(line, want) || strings.Count(line, "\n") != 1 ||
		!strings.Contains(line, "/nonexistent/framework") {
		t.Fatalf("--log-file receipt is not one clean line: %q", line)
	}
}
