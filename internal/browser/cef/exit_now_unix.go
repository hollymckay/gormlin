//go:build darwin || linux

package cef

// #include <unistd.h>
import "C"

// ExitNow ends the process at once: nothing of the engine's or the C library's own teardown runs.
func ExitNow(code int) { C._exit(C.int(code)) }
