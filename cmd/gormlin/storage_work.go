package main

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/storagesweep"
)

// storageWork answers the storage sweep's questions about child, DAG, goal and command jobs from their owners:
// the goals say which jobs they still use, the jobs home says which DAG runs have not finished, and the conversation
// store says whether a child's result reached its parent.
type storageWork struct {
	files *jobfiles.Store
	store *conversation.Store
}

var _ storagesweep.Work = storageWork{}

func (w storageWork) Holds(ctx context.Context, all bool) (storagesweep.Holds, error) {
	if all {
		held, err := goals.AllChildHolds(ctx, w.files)
		return storagesweep.Holds{AnyGoalChildren: held}, err
	}
	active, err := goals.ActiveChildHolds(ctx, w.files)
	if err != nil {
		return storagesweep.Holds{}, err
	}
	runs, err := w.files.ListUnfinished(jobfiles.TrackedDAGKind)
	if err != nil {
		return storagesweep.Holds{}, fmt.Errorf("read unfinished DAG runs: %w", err)
	}
	out := storagesweep.Holds{ActiveGoalChildren: active, UnfinishedRuns: make(map[string]bool, len(runs))}
	for _, run := range runs {
		out.UnfinishedRuns[run.ID] = true
	}
	return out, nil
}

// ChildSettled is the child half of deleting a Jobs run, in its unattended form: a child with a turn running, or a
// result that cannot be shown to have reached its parent, is not settled, because a timer must never move away the
// only copy of a result.
func (w storageWork) ChildSettled(ctx context.Context, job jobfiles.Job) error {
	return w.store.VerifyChildJobDeletion(jobfiles.WithUnattendedDelete(ctx), job)
}
