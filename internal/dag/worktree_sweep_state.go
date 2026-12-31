package dag

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// settledRun: nothing in the run can still act. Every attempt is terminal and
// fully admitted and no hold is open; a stop that never settled (an attempt
// still running after stop_run, gormlin_bugs:547) keeps every checkout.
func settledRun(run *runDoc) bool {
	for _, task := range run.Tasks {
		for _, attempt := range task.Attempts {
			if !terminalAttempt(attempt.State) || attempt.AdmissionPending != nil || activeHold(run, attempt.ID) {
				return false
			}
		}
	}
	return true
}

// liveWorktrees counts the checkouts the run record says still exist.
func liveWorktrees(run *runDoc) int { return countLiveWorktrees(run, nil) }

func countLiveWorktrees(run *runDoc, selected func(seam.OpaqueID) bool) int {
	n := 0
	for _, task := range run.Tasks {
		for _, attempt := range task.Attempts {
			if wt := attempt.Worktree; wt != nil && wt.State != "removed" && wt.State != "empty" && (selected == nil || selected(attempt.ID)) {
				n++
			}
		}
	}
	return n
}

// runEndedAt is when the run ended, from its record: EndedAt, stamped when it
// became terminal; for runs that ended before that field existed, the latest
// event the record holds (log lines other than the cleanup's own, attempt
// results, reports and holds). Never a file time. Zero when unknown.
func runEndedAt(run *runDoc) (time.Time, string) {
	if t := parseTime(run.EndedAt); !t.IsZero() {
		return t, "ended_at"
	}
	latest := parseTime(run.CreatedAt)
	bump := func(raw string) {
		if t := parseTime(raw); t.After(latest) {
			latest = t
		}
	}
	for _, line := range run.Logs {
		if !strings.HasPrefix(line.Event, "worktree_") {
			bump(line.CreatedAt)
		}
	}
	for _, task := range run.Tasks {
		for _, attempt := range task.Attempts {
			bump(attempt.CreatedAt)
			for _, result := range attempt.Results {
				bump(result.ObservedAt)
			}
			for _, report := range attempt.Reports {
				bump(report.CreatedAt)
			}
		}
	}
	for _, hold := range run.Holds {
		bump(hold.UpdatedAt)
	}
	return latest, "last_run_event"
}

func keptText(kept map[string]int) string {
	causes := make([]string, 0, len(kept))
	for cause := range kept {
		causes = append(causes, cause)
	}
	sort.Strings(causes)
	parts := make([]string, 0, len(causes))
	for _, cause := range causes {
		parts = append(parts, fmt.Sprintf("%s=%d", cause, kept[cause]))
	}
	return strings.Join(parts, ",")
}

// runFolder is the <worktrees root>/<run> folder of a validated checkout path.
func runFolder(path string) string { return filepath.Dir(filepath.Clean(path)) }
