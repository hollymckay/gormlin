//go:build windows

package cef

import "golang.org/x/sys/windows"

// ExitNow ends the process at once: nothing of the engine's or the C library's own teardown runs.
func ExitNow(code int) { _ = windows.TerminateProcess(windows.CurrentProcess(), uint32(code)) }
