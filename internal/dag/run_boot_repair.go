package dag

import (
	"context"
	"errors"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// preparePinnedBootRepair freezes one exact legacy envelope repair before the
// caller enters the writer. It does no registry publication or callbacks.
// The returned pin and attempted envelope belong to the caller until a
// confirmed projection or a provably unattempted write.
func preparePinnedBootRepair(ctx context.Context, jobs *jobfiles.Store, expected jobfiles.Job, run *runDoc) (attempt *runWriteAttempt, err error) {
	if ctx == nil || jobs == nil || run == nil || run.RunID == "" || expected.ID != string(run.RunID) {
		return nil, errors.New("the boot repair identity is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	want := envelopeState(run)
	cause := runCause(run, want)
	if expected.State == want && expected.Cause == cause {
		return nil, errors.New("the run envelope does not need boot repair")
	}
	if err := runEntriesPresent(run); err != nil {
		return nil, err
	}
	frozen, err := cloneRun(run)
	if err != nil {
		return nil, err
	}
	pin, err := jobs.BeginFinalization(expected.ID)
	if err != nil {
		return nil, err
	}
	owned := true
	defer func() {
		if owned {
			pin.Close()
		}
	}()
	current, archived, err := jobs.ReadRetained(expected.ID)
	if err != nil {
		return nil, err
	}
	if archived || !reflect.DeepEqual(current, expected) {
		return nil, errors.New("the exact boot repair envelope changed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Keep the original bytes, title, owner, and creation timestamp. Only
	// the derived envelope fields are repaired; no run fact is rewritten.
	next := current
	next.RecoveryPending = recoveryPending(frozen)
	next.State, next.Cause = want, cause
	result := &runWriteAttempt{store: jobs, pin: pin, expected: current, prepared: jobfiles.PrepareActiveReplacement(next), next: frozen}
	owned = false
	return result, nil
}
