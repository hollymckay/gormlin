//go:build windows

package jobprocess

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func inExactJob(t *testing.T, process, job windows.Handle) bool {
	t.Helper()
	var member int32
	r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob").Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&member)))
	if r == 0 {
		t.Fatal(err)
	}
	return member != 0
}
