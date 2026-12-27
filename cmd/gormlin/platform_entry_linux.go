//go:build linux

package main

import (
	"fmt"
	"io"
	"runtime"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Bootstrap and the Views host both run on the process's original Linux thread.
func lockCEFMainThread() { runtime.LockOSThread() }

func runOnPlatform(args []string, stdout, stderr io.Writer, gate Gate, gateErr error) int {
	code := exitFailure
	err := cef.RunMainThread(func() error {
		code = cef.EndProcess(run(args, stdout, stderr, gate, gateErr))
		return nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "gormlin: CEF main thread: %v\n", err)
		alertEarlyFailureArgs("cef-main-thread", err, args, stderr)
		return exitFailure
	}
	return code
}
