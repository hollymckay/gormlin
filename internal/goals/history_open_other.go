//go:build !windows

package goals

import "os"

func openHistory(path string) (*os.File, error) { return os.Open(path) }

func replaceHistory(tmp, path string) error { return os.Rename(tmp, path) }
