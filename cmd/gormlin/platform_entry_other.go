//go:build !darwin && !linux

package main

import (
	"io"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

func lockCEFMainThread() {}

func runOnPlatform(args []string, stdout, stderr io.Writer, gate Gate, gateErr error) int {
	return cef.EndProcess(run(args, stdout, stderr, gate, gateErr))
}
