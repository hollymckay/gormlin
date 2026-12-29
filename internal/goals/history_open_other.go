//go:build !windows

package goals

import "os"

func openHistory(path string) (*os.File, error) { return os.Open(path) }
