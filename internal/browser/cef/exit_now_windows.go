//go:build windows

package cef

import "golang.org/x/sys/windows"

func exitNow(code int) { _ = windows.TerminateProcess(windows.CurrentProcess(), uint32(code)) }
