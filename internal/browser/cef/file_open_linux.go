//go:build linux

package cef

import (
	"os"
	"path/filepath"
)

// FileOpenHere tells whether this process, which is the browser process too,
// holds the file at path open.
func FileOpenHere(path string) bool {
	descriptors, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	for _, d := range descriptors {
		if target, err := os.Readlink("/proc/self/fd/" + d.Name()); err == nil && target == path {
			return true
		}
	}
	return false
}
