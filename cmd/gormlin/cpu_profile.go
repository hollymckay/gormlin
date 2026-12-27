package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"time"
)

// cpuProfileFilePrefix names the CPU profile written under <launch root>/logs;
// the suffix is the Unix time the capture began.
const cpuProfileFilePrefix = "cpu-"

// armCPUProfile records what the host's own code spends processor time on
// (diagnostics only, --cpu-profile-after-seconds and --cpu-profile-seconds).
// An application that is busy while nothing is happening cannot say why from
// its log: the work that costs the time is the work nobody thought to log.
// The capture starts N seconds after boot (0 = at once, when the log file
// opens, so the boot itself is in it), runs for the given length, and lands
// next to the JSON log; `go tool pprof -top <executable> <file>` reads it. A
// receipt names the path. Without the flag (armed false), or with a negative
// start, nothing is armed.
// Only Go threads are sampled; the browser engine's own threads are not. On
// Windows the sampler counts a Go thread that waits inside a system call or
// native call (runtime.cgocall: a file open, WaitForSingleObject, a pipe
// read) as running, so there the profile's seconds are thread time, waiting
// included, not processor time: process_cpu_s in the runtime receipt is the
// processor time.
func armCPUProfile(log *slog.Logger, logsDir string, armed bool, afterSeconds, forSeconds int) {
	if !armed || afterSeconds < 0 {
		return
	}
	if forSeconds <= 0 {
		forSeconds = 30
	}
	log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "cpu-profile-armed",
		"after_seconds", afterSeconds, "for_seconds", forSeconds, "dir", logsDir,
		"elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds())
	c := &cpuCapture.state
	cpuCapture.mu.Lock()
	*c = cpuCaptureState{log: log, forSeconds: forSeconds}
	cpuCapture.mu.Unlock()
	start := func() {
		cpuCapture.mu.Lock()
		defer cpuCapture.mu.Unlock()
		if c.stopped {
			return
		}
		path := filepath.Join(logsDir, fmt.Sprintf("%s%d.pprof", cpuProfileFilePrefix, time.Now().Unix()))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err == nil {
			err = pprof.StartCPUProfile(file)
		}
		if err != nil {
			log.Error("cpu profile failed", "effect", "cpu_profile_not_written", "module", "cli", "receipt", true, "stage", "cpu-profile",
				"error_type", fmt.Sprintf("%T", err), "error", err.Error(), "path", path)
			if file != nil {
				_ = file.Close()
			}
			return
		}
		c.file, c.path = file, path
		c.timer = time.AfterFunc(time.Duration(forSeconds)*time.Second, func() {
			cpuCapture.mu.Lock()
			defer cpuCapture.mu.Unlock()
			c.finish("elapsed")
		})
	}
	if afterSeconds == 0 {
		start()
		return
	}
	cpuCapture.mu.Lock()
	defer cpuCapture.mu.Unlock()
	if !c.stopped {
		c.timer = time.AfterFunc(time.Duration(afterSeconds)*time.Second, start)
	}
}

// cpuCapture is the process's one armed CPU profile; mu orders its start, its
// timed finish and stopCPUProfile, so no profile file opens after a stop returns.
var cpuCapture struct {
	mu    sync.Mutex
	state cpuCaptureState
}

type cpuCaptureState struct {
	log        *slog.Logger
	forSeconds int
	stopped    bool
	timer      *time.Timer // the pending start, then the pending finish
	file       *os.File    // open while the capture runs
	path       string
}

// finish stops a running capture and closes its file; cpuCapture.mu is held.
func (c *cpuCaptureState) finish(reason string) {
	if c.file == nil {
		return
	}
	pprof.StopCPUProfile()
	closeErr := c.file.Close()
	c.file = nil
	c.log.Info("boot receipt", "module", "cli", "receipt", true, "stage", "cpu-profile",
		"path", c.path, "seconds", c.forSeconds, "reason", reason, "close_error", fmt.Sprint(closeErr),
		"elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds())
}

// stopCPUProfile cancels a pending capture and ends a running one, and returns
// only once its file is closed, because the browser-MCP root is removed next
// and an open file would keep (on Windows) or outlive (elsewhere) that removal.
func stopCPUProfile() {
	cpuCapture.mu.Lock()
	defer cpuCapture.mu.Unlock()
	c := &cpuCapture.state
	c.stopped = true
	if c.timer != nil {
		c.timer.Stop() // a start or finish already running waits on mu and then sees stopped or no file
	}
	c.finish("stopped")
}
