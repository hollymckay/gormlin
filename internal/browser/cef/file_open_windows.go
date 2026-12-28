//go:build windows

package cef

import (
	"errors"
	"syscall"
)

const errorSharingViolation = syscall.Errno(32)

// FileOpenHere tells whether the file at path is held open: Windows then
// refuses to open it for this process alone.
func FileOpenHere(path string) bool {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	file, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err == nil {
		syscall.CloseHandle(file)
	}
	return errors.Is(err, errorSharingViolation)
}
