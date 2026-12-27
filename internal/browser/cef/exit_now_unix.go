//go:build darwin || linux

package cef

// #include <unistd.h>
import "C"

func exitNow(code int) { C._exit(C.int(code)) }
