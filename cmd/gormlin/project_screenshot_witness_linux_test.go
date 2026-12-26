//go:build linux && ceftrustedinput

package main

import (
	"fmt"

	"os"

	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
)

// Compile with -tags ceftrustedinput and run the test binary under Xvfb.
// Place the staged CEF runtime (or a symlink to it) in cef/ beside the binary
// and set GORMLIN_PROJECT_SCREENSHOT_CEF to that directory. CEF re-executes
// the test binary for its renderer, and the child looks for the adjacent cef/.
func TestMain(m *testing.M) {
	dir := os.Getenv("GORMLIN_PROJECT_SCREENSHOT_CEF")
	if dir == "" {
		os.Exit(m.Run())
	}
	rc, err := cef.Bootstrap(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if rc >= 0 {
		os.Exit(rc)
	}
	code := 0
	if err := cef.RunMainThread(func() error {
		code = m.Run()
		return nil
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(code)
}
