package goals

import (
	"bytes"
	"encoding/json"
	"runtime"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// unchangedOnDisk reports whether saving would write exactly what was read:
// the same envelope (all of it but the time of writing) and the same body.
// Such a save is skipped. A caller that
// records something already recorded (a child's outcome reported again on
// every pass, a cancellation observed twice) then does not rewrite the file,
// move its time, or tell every reader that the goal changed. A goal that was
// never read from disk has no body to compare and is always written.
func unchangedOnDisk(read, next jobfiles.Job) bool {
	if len(read.Body) == 0 || read.ID != next.ID || read.Kind != next.Kind || read.Title != next.Title || read.State != next.State ||
		read.RecoveryPending != next.RecoveryPending || read.Cause != next.Cause || read.Owner != next.Owner || !read.CreatedAt.Equal(next.CreatedAt) {
		return false
	}
	var onDisk bytes.Buffer
	if json.Compact(&onDisk, read.Body) != nil {
		return false
	}
	return bytes.Equal(onDisk.Bytes(), next.Body)
}

// noteUnchangedSave reports who keeps saving a goal without changing it: one
// line a minute at most, with the goal, the count since the last line and the
// function that asked, so a writer that records the same thing on every pass
// is named by the log instead of found by profiling. It takes s.mem for the
// count only; the line is logged after it is released.
func (s *Store) noteUnchangedSave(id string) {
	now := time.Now()
	s.mem.Lock()
	s.unchanged.count++
	if now.Sub(s.unchanged.logged) < time.Minute {
		s.mem.Unlock()
		return
	}
	skipped := s.unchanged.count
	s.unchanged.logged, s.unchanged.count = now, 0
	s.mem.Unlock()
	s.logEvent("goal save skipped: nothing changed", "receipt", true, "goal_id", id, "skipped_since_last_line", skipped,
		"asked_by", savingCaller(), "effect", "the goal file was not rewritten and no reader was told it changed")
}

// savingCaller names the first function above the store's own save path.
func savingCaller() string {
	pcs := make([]uintptr, 12)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		name := frame.Function
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if name != "" && !strings.HasSuffix(name, ".save") && !strings.HasSuffix(name, ".mutate") {
			return name
		}
		if !more {
			return "unknown"
		}
	}
}
