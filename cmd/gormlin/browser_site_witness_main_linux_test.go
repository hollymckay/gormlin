//go:build cefsitewitness

package main

import (
	"fmt"
	"os"
	"runtime"

	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Run one cefsitewitness test per process under Xvfb, with
// GORMLIN_CEF_RELEASE_DIR naming the pinned Linux CEF runtime folder and
// "witness --ignore-certificate-errors" after the test flags. Its CEF
// children re-exec this binary.
func TestMain(m *testing.M) {
	runtime.LockOSThread()
	code, err := cef.Bootstrap(os.Getenv("GORMLIN_CEF_RELEASE_DIR"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if code >= 0 {
		os.Exit(code)
	}
	if err := cef.RunMainThread(func() error { code = m.Run(); return nil }); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(code)
}

// the witness has a display of its own
