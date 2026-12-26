package main

import (
	"log/slog"
	"os"

	"syscall"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/capture"
)

const crashChildEnv = "GORMLIN_CRASH_CHILD_LOGS"

// A native call into address 0 raises 0xc0000005 outside Go code; the runtime
// prints that trace with print(), which SetCrashOutput does not copy.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if handled, code := computerUseWorkerMain(os.Args[1:], os.Stdout, os.Stderr); handled {
			os.Exit(code)
		}
		if handled, code := capture.WorkerMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
			os.Exit(code)
		}
	}
	if dir := os.Getenv(crashChildEnv); dir != "" {
		armCrashOutput(slog.New(slog.DiscardHandler), dir, "childsession", true)
		_, _, _ = syscall.SyscallN(0)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
