package dag

import (
	"slices"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The jobs scan and the registry share this immutable row. It answers lists,
// routing and recovery discovery, never a single-run read or a write.
type runRow struct {
	seam.DAGRunSummary
	goal                       seam.GoalDAGRunObservation
	goalErr                    error
	tagged, heldOnly, goalWait bool
	tasks                      []taskTitle
	origins                    []seam.OpaqueID
	holds                      []holdKey
	cancels                    []CancelWork
	retries                    []QueuedRetryKey
	live                       map[seam.OpaqueID]attemptHost
}
type taskTitle struct {
	id    seam.OpaqueID
	title string
}
type holdKey struct {
	id                     seam.OpaqueID
	sequence               int64
	operation, call, state string
}

func runHeader(r *runDoc) *runRow {
	row := &runRow{DAGRunSummary: summarize(r), tagged: r.GoalTagOperationID != "", retries: queuedRetryKeys(r)}
	row.goal, row.goalErr = goalRunObservation(r, "")
	if !terminalGoalDAGRun(r.State) {
		row.heldOnly = goalHeldOnly(r)
		row.goalWait = r.GoalID != "" && (len(goalHeldTasks(r)) > 0 || slices.ContainsFunc(r.Tasks, openWaitsForGoal))
	}
	for _, t := range r.Tasks {
		row.tasks = append(row.tasks, taskTitle{t.ID, t.Spec.Title})
		for _, a := range t.Attempts {
			row.origins = append(row.origins, a.WorkOriginID)
		}
	}
	for _, h := range r.Holds {
		row.holds = append(row.holds, holdKey{h.ID, h.Sequence, h.Operation, h.ToolCallID, h.State})
	}
	for _, c := range r.Cancels {
		if c.Response != "" {
			t, a := r.attempt(c.AttemptID)
			if a == nil || t.Current != a.ID || terminalAttempt(a.State) {
				continue
			}
		}
		row.cancels = append(row.cancels, CancelWork{CommandID: c.CommandID, RunID: r.RunID, TaskID: c.TaskID, AttemptID: c.AttemptID, WorkOriginID: c.WorkOriginID, Answered: c.Response})
	}
	return row
}

func (r *runRow) summary() seam.DAGRunSummary {
	out := r.DAGRunSummary
	if out.Progress != nil {
		v := *out.Progress
		out.Progress = &v
	}
	if out.EndedAt != nil {
		v := *out.EndedAt
		out.EndedAt = &v
	}
	return out
}

func (r *runRow) hasHold(id seam.OpaqueID) bool {
	for _, h := range r.holds {
		if h.id == id {
			return true
		}
	}
	return false
}

type indexedRun struct {
	row    *runRow
	repair bool
	err    error
}

var runIndex = jobfiles.DeclareIndex(kindDAG, func(job jobfiles.Job) indexedRun {
	r, err := decodeRun(job)
	if err != nil {
		return indexedRun{err: err}
	}
	state := envelopeState(r)
	if r.State == "held" && cutOffUnfinished(r) || r.StopRequested && !terminalGoalDAGRun(r.State) || job.State != state || job.Cause != runCause(r, state) {
		return indexedRun{repair: true}
	}
	return indexedRun{row: runHeader(r)}
})
