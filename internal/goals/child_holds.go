package goals

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ChildHolds is which jobs a goal lists as its work: job id (a child agent's assignment or a command job) to the
// goal that lists it. The storage sweep reads it to leave alone the jobs of a goal that is still running and to keep
// the child jobs any goal still lists.
type ChildHolds map[string]string

// ActiveChildHolds is the children of every goal that is not completed or stopped (running, paused or blocked).
// It reads the goals the jobs home lists as unfinished, from its index, never the archive: an archived goal is finished.
// A goal that cannot be read is an error, never a goal with no children.
func ActiveChildHolds(ctx context.Context, files *jobfiles.Store) (ChildHolds, error) {
	if files == nil {
		return nil, fmt.Errorf("goal work ownership is unavailable")
	}
	goalJobs, err := files.ListUnfinished(KindGoal)
	if err != nil {
		return nil, fmt.Errorf("read unfinished goals: %w", err)
	}
	holds := ChildHolds{}
	for _, job := range goalJobs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := collectChildHolds(ctx, job, holds, true); err != nil {
			return nil, err
		}
	}
	return holds, nil
}

// AllChildHolds is the children of every retained goal, hot and archived, finished or not.
func AllChildHolds(ctx context.Context, files *jobfiles.Store) (ChildHolds, error) {
	if files == nil {
		return nil, fmt.Errorf("goal work ownership is unavailable")
	}
	holds := ChildHolds{}
	_, _, err := files.ScanRetainedKind(ctx, KindGoal, func(e jobfiles.RetainedEntry) error {
		if e.Problem != "" {
			return jobfiles.RetainedProblemError(e)
		}
		if e.Job.Kind != KindGoal {
			return nil
		}
		return collectChildHolds(ctx, e.Job, holds, false)
	})
	if err != nil {
		return nil, fmt.Errorf("read retained goal work: %w", err)
	}
	return holds, nil
}

// The sweep needs neither the goal's plan nor its usage records. Inline
// goals have a children array; sidecars have mutable child rows.
func collectChildHolds(ctx context.Context, job jobfiles.Job, holds ChildHolds, active bool) error {
	var head struct {
		State        seam.GoalState `json:"state"`
		HistoryBytes int64          `json:"history_bytes"`
		Children     []childRecord  `json:"children"`
	}
	if err := json.Unmarshal(job.Body, &head); err != nil {
		return fmt.Errorf("read goal %s: %w", job.ID, err)
	}
	if active && (head.State == seam.GoalCompleted || head.State == seam.GoalStopped) {
		return nil
	}
	if head.HistoryBytes > 0 {
		hs := processHistory.Load()
		if hs == nil {
			return fmt.Errorf("goals: authority unavailable")
		}
		g := &goal{job: job}
		g.body.HistoryBytes = head.HistoryBytes
		if err := hs.projectHistory(ctx, g, []string{"children"}); err != nil {
			return err
		}
		head.Children = g.body.Children
	}
	for _, c := range head.Children {
		holds[string(c.WorkOriginID)] = job.ID
	}
	return nil
}
