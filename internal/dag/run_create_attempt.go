package dag

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
)

// runCreateAttempt is the exact one-shot create owned by the registry. The
// caller reserves the run ID and global sequence before preparing it and
// keeps this value until exact finalization or a proven unattempted create.
type runCreateAttempt struct {
	store    *jobfiles.Store
	pin      *jobfiles.FinalizationPin
	prepared jobfiles.Job
	next     *runDoc
	notice   func()
	called   bool
	entered  bool
}

// preparePinnedRunCreate runs outside registry/owner locks. Live-only
// (json:"-") fields stay in memory and are not saved.
func preparePinnedRunCreate(ctx context.Context, jobs *jobfiles.Store, run *runDoc) (*runCreateAttempt, error) {
	if ctx == nil || jobs == nil || run == nil || run.RunID == "" || run.Sequence <= 0 ||
		parseTime(run.CreatedAt).IsZero() {
		return nil, errors.New("the new run's exact retained identity is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch run.State {
	case "pending", "running", "held", "completed", "failed", "cancelled", "interrupted":
	default:
		return nil, errors.New("the new run's state is unavailable")
	}
	frozen, err := cloneRun(run)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(frozen)
	if err != nil {
		return nil, err
	}
	state := envelopeState(frozen)
	prepared := jobfiles.PrepareAbsentJob(jobfiles.Job{ID: string(frozen.RunID), Kind: kindDAG, Title: frozen.Title,
		State: state, RecoveryPending: recoveryPending(frozen), Cause: runCause(frozen, state), CreatedAt: parseTime(frozen.CreatedAt),
		Owner: jobfiles.Owner{ConversationID: string(frozen.Parent.ConversationID), StandingAgentID: string(frozen.Parent.StandingAgentID)}, Body: body})
	pin, err := jobs.BeginFinalization(prepared.ID)
	if err != nil {
		return nil, err
	}
	return &runCreateAttempt{store: jobs, pin: pin, prepared: prepared, next: frozen}, nil
}

// writePinnedRunCreate is one-shot. Once it may have entered the writer, a
// retry must sync this exact prepared envelope and finalize this same pin; it
// must not infer no effect from a later missing file or issue another create.
func writePinnedRunCreate(ctx context.Context, attempt *runCreateAttempt) (created, entered bool, err error) {
	if ctx == nil || attempt == nil || attempt.store == nil || attempt.pin == nil || attempt.called {
		return false, false, errors.New("the original run creation attempt is unavailable")
	}
	attempt.called = true
	defer func() {
		if value := recover(); value != nil {
			attempt.entered = attempt.notice != nil
			panic(value)
		}
	}()
	created, entered, err = attempt.store.CreateIfAbsentPinned(ctx, attempt.prepared, attempt.pin, &attempt.notice)
	attempt.entered = entered
	return created, entered, err
}
