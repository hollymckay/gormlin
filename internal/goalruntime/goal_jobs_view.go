package goalruntime

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// attachRuns fills each view's Runs with the goal's jobs: the Jobs runs
// recorded for it and its command job children, tagged or started by it,
// newest first and at most MaxGoalRuns. The current projection carries them
// too (the expanded plan and the Board read it); a collapsed summary,
// history page or selection catalog carries none. A failed list leaves that part out and logs the
// cause; goal state never depends on it.
func (r *Runtime) attachRuns(ctx context.Context, page *seam.GoalReadReply) {
	for i := range page.Goals {
		page.Goals[i].Runs = []seam.GoalRunRef{}
		if page.History != nil || page.Goals[i].HistoryOmitted && page.Projection != seam.GoalReadCurrent {
			continue
		}
		id := page.Goals[i].GoalID
		all, more := []seam.GoalRunRef{}, false
		started := time.Now()
		var runsTook, jobsTook time.Duration
		if r.runs != nil {
			runs, runsMore, err := r.runs.ListGoalRuns(ctx, id, seam.MaxGoalRuns)
			runsTook = time.Since(started)
			if err != nil {
				slog.Warn("goal runs not listed", "module", "goals", "goal_id", id, "cause", err.Error(), "effect", "goal shown without its Jobs runs")
			} else {
				all, more = append(all, runs...), runsMore
			}
		}
		jobsStarted := time.Now()
		jobs, jobsMore, err := r.store.ChildJobRuns(ctx, id, seam.MaxGoalRuns)
		jobsTook = time.Since(jobsStarted)
		// A goal read that waits here says which list cost it (Board goal reads held ~850 ms on 0.1.545).
		if total := time.Since(started); total >= 250*time.Millisecond {
			slog.Info("goal runs attach slow", "module", "goals", "goal_id", id, "dag_runs_ms", runsTook.Milliseconds(),
				"command_jobs_ms", jobsTook.Milliseconds(), "total_ms", total.Milliseconds(), "effect", "the goal read waited for its Jobs list")
		}
		if err != nil {
			slog.Warn("goal command jobs not listed", "module", "goals", "goal_id", id, "cause", err.Error(), "effect", "goal shown without its command jobs")
		} else {
			all, more = append(all, jobs...), more || jobsMore
		}
		sort.SliceStable(all, func(a, b int) bool { return all[a].CreatedAt.After(all[b].CreatedAt) })
		if len(all) > seam.MaxGoalRuns {
			all, more = all[:seam.MaxGoalRuns], true
		}
		page.Goals[i].Runs, page.Goals[i].RunsMore = all, more
	}
}
