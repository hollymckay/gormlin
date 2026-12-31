package goalruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/goals"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// CheckInOnParkedGoals starts a check-in turn for every active goal whose
// agent has been idle for the interval on work that has not reported. A goal
// that waits on its jobs, runs or helper agents continues when one of them
// ends; this is what continues it when none of them does, so an active goal
// is worked on until it is complete, paused, stopped, blocked or out of budget.
// It returns how many check-ins it started.
func (r *Runtime) CheckInOnParkedGoals(ctx, lifetime context.Context, store commandBoundaryStore, interval time.Duration, selectCurrent GoalContinuationSelection) (int, error) {
	if r == nil || r.store == nil || store == nil || selectCurrent == nil || interval <= 0 {
		return 0, fmt.Errorf("goal check-in lacks the goal store, the conversation store, the current selection or an interval")
	}
	now := time.Now().UTC()
	due, err := r.store.DueCheckIns(ctx, now, interval)
	if err != nil {
		return 0, err
	}
	started := 0
	var failures error
	for _, candidate := range due {
		if candidate.StartupResume != nil {
			if err := r.runStartupResume(ctx, candidate); err != nil {
				failures = errors.Join(failures, fmt.Errorf("goal %s startup Resume: %w", candidate.GoalID, err))
			}
			continue
		}
		idle := now.Sub(candidate.IdleSince).Round(time.Second)
		if err := r.checkIn(ctx, lifetime, store, candidate, selectCurrent); err != nil {
			failures = errors.Join(failures, fmt.Errorf("goal %s check-in: %w", candidate.GoalID, err))
			continue
		}
		started++
		if candidate.ProviderRetry {
			slog.Default().Info("goal provider retry started", "module", "goals", "goal_id", candidate.GoalID, "failure_count", candidate.ProviderFailures,
				"waited", now.Sub(candidate.IdleSince).Round(time.Second).String(), "cause", candidate.ProviderCause,
				"effect", "the goal's agent takes a turn again; a further transient failure waits longer")
			continue
		}
		if candidate.HostRestart {
			cause, effect := "host_shutdown", "the previous process's shutdown cut off this goal's turn; the goal's agent takes one turn to continue it"
			if candidate.Crash {
				cause, effect = "crash", "the previous process crashed while this goal was active; the goal's agent takes one turn to check its state and continue it"
			}
			slog.Default().Info("goal resumed after host restart", "module", "goals", "receipt", true, "goal_id", candidate.GoalID,
				"previous_operation_id", candidate.InterruptedOperationID, "boot_epoch", candidate.BootEpoch,
				"interrupted_at", candidate.IdleSince, "decision", "one_continuation_admitted", "cause", cause,
				"crash_resume_count", candidate.CrashResumeCount, "effect", effect)
			continue
		}
		slog.Default().Info("goal check-in started", "module", "goals", "receipt", true, "goal_id", candidate.GoalID,
			"idle_since", candidate.IdleSince, "idle_seconds", int64(idle.Seconds()), "interval_seconds", int64(interval.Seconds()),
			"outstanding_work_count", candidate.Outstanding, "effect", "the goal's agent takes a turn to check the work it is waiting on")
	}
	return started, failures
}

// checkIn reads the current selection first: a goal whose route cannot be
// selected right now stays parked and is tried again at the next tick. Once the
// boundary has decided to continue, a failed admission blocks the goal with
// the cause, as a child's end does, so it never reads as active with nothing
// coming.
func (r *Runtime) checkIn(ctx, lifetime context.Context, store commandBoundaryStore, candidate goals.CheckInCandidate, selectCurrent GoalContinuationSelection) error {
	page, err := r.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: candidate.GoalID, PrincipalID: candidate.PrincipalID, Limit: 1})
	if err != nil {
		return err
	}
	if len(page.Goals) != 1 {
		return fmt.Errorf("goal check-in target is unavailable")
	}
	target := page.Goals[0].Target
	route, revision, err := selectCurrent(ctx, target)
	if err != nil {
		return fmt.Errorf("current model selection: %w", err)
	}
	command := seam.NewOpaqueID()
	receipt := seam.GoalReceipt{GoalID: candidate.GoalID, CommandID: command}
	caller := seam.GoalCommandContext{PrincipalID: candidate.PrincipalID, SourceConversationID: target.Current.ConversationID}
	err = r.observeCommandBoundary(ctx, lifetime, store, receipt, caller, seam.WorkBindingIntent{}, &route, revision, !candidate.HostRestart, candidate.HostRestart)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return errors.Join(err, r.store.RecordChildJobContinuationFailure(recordCtx, candidate.GoalID, command, err.Error()))
}
