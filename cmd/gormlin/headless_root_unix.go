//go:build unix

package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
)

// headlessPIDGone reports true only when kill(pid, 0) fails with ESRCH; EPERM or any other answer keeps the root.
// A pid above MaxInt32 is kept, because pid_t would truncate it to a negative value that names a process group.
func headlessPIDGone(pid int) bool {
	if pid <= 0 || pid > math.MaxInt32 {
		return false
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// restrictHeadlessDir sets mode 0700 and reads it back.
func restrictHeadlessDir(path string) error {
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	return verifyHeadlessDirPrivate(path)
}

// verifyHeadlessDirPrivate requires a real directory (lstat) with mode 0700.
func verifyHeadlessDirPrivate(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s is %v, want a directory with mode 0700", path, info.Mode())
	}
	return nil
}
