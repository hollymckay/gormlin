package dag

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// runWriteAttempt owns the original pinned replacement until it can be
// projected or is proven not to have entered the writer. It has no authority
// to clear an ambiguous write by observing the old envelope again.
type runWriteAttempt struct {
	store    *jobfiles.Store
	pin      *jobfiles.FinalizationPin
	expected jobfiles.Job
	prepared jobfiles.Job
	next     *runDoc
	notice   func()
	entered  bool
}

func preparePinnedRunAttempt(ctx context.Context, jobs *jobfiles.Store, expected jobfiles.Job, before, after *runDoc) (attempt *runWriteAttempt, err error) {
	if ctx == nil || jobs == nil || before == nil || after == nil || before.RunID == "" || before.RunID != after.RunID {
		return nil, errors.New("the run write target is incomplete")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	frozen, err := cloneRun(after)
	if err != nil {
		return nil, err
	}
	pin, err := jobs.BeginFinalization(string(before.RunID))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			pin.Close()
		}
	}()
	job, archived, err := jobs.ReadRetained(string(before.RunID))
	if err != nil {
		return nil, err
	}
	if archived {
		return nil, errors.New("the run is archived")
	}
	// Compare-and-swap: another writer changed the saved run since it was read.
	if !reflect.DeepEqual(job, expected) {
		return nil, errors.New("the exact retained run envelope changed")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(frozen)
	if err != nil {
		return nil, err
	}
	next := job
	next.RecoveryPending = recoveryPending(frozen)
	next.Body, next.Title = body, frozen.Title
	next.State = envelopeState(frozen)
	next.Cause = runCause(frozen, next.State)
	return &runWriteAttempt{store: jobs, pin: pin, expected: job, prepared: jobfiles.PrepareActiveReplacement(next), next: frozen}, nil
}

// writePinnedRunAttempt is invoked without a DAG registry lock. The retained
// owner and notification slot already exist before the writer may be entered.
func writePinnedRunAttempt(ctx context.Context, attempt *runWriteAttempt) (matched, entered bool, err error) {
	defer func() {
		if value := recover(); value != nil {
			attempt.entered = attempt.notice != nil
			panic(value)
		}
	}()
	matched, entered, err = attempt.store.ReplaceActiveIfUnchangedPinned(ctx, attempt.expected, attempt.prepared, attempt.pin, &attempt.notice)
	attempt.entered = entered
	return matched, entered, err
}
