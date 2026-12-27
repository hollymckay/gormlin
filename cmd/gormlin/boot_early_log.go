package main

// boot_early_log.go covers early diagnostic sinks.

import (
	"io"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const (
	logFileName = "gormlin.log.jsonl"
)

func earlyBootLog(flags cliFlags, stderr io.Writer) (*diag.AsyncSink, *diag.Ring, string, slog.Handler, *diag.EarlyBuffer, *slog.Logger) {
	// The stderr sink exists before anything that can fail, so an induced
	// failure (an unwritable data root, observation 9) still reports its
	// typed cause through a diag sink rather than a bare panic. It is
	// asynchronous and bounded (diag.AsyncSink): a parent that stops draining
	// the pipe costs dropped stderr lines, never a blocked goroutine — the
	// synchronous version froze the shell's STA thread on its first receipt
	// and hung the process.
	stderrSink := diag.NewAsyncSink(diag.NewStderrSink(stderr), diag.DefaultStderrQueueCapacity)
	ring := diag.NewRing()
	sessionID := string(seam.NewOpaqueID())
	ringHandler := diag.NewRingHandler(ring)
	earlyLog := diag.NewEarlyBuffer(diag.DefaultEarlyBufferLimit) // into the file once it opens (boot_hold.go)
	earlyHandler := diag.New(stderrSink, ringHandler, earlyLog.Handler())
	applyLaunchLevel(earlyHandler, flags)
	early := slog.New(earlyHandler).With("session_id", sessionID)
	return stderrSink, ring, sessionID, ringHandler, earlyLog, early
}
