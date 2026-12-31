package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/goalruntime"
	"github.com/jeffpierce/gormlin/internal/jobcontrol"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// goalChildJobTimeout bounds the goal work of one job's terminal observation.
const goalChildJobTimeout = 30 * time.Second

// composeGoalChildJobs makes a background command job started by a goal-bound
// tool call child work of that goal: the job is linked before it launches, and
// its end is recorded on the child and continues a goal parked on it. The
// returned goal recovery first resolves linked jobs that ended while no
// observer was composed (a restart interrupts them before goals compose), then
// recovers unbound continuations.
func composeGoalChildJobs(lifetime context.Context, jobs *jobcontrol.Authority, store *conversation.Store, goals *goalruntime.Runtime,
	selectRoute goalruntime.GoalContinuationSelection, principal, standing seam.OpaqueID, log *slog.Logger) (func(context.Context) error, func(context.Context) error, <-chan struct{}) {
	retryNeeded := make(chan struct{}, 1)
	recoverContinuations := func(ctx context.Context) error {
		return goals.RecoverUnboundContinuations(ctx, lifetime, store, principal, standing, selectRoute)
	}
	var read goalruntime.ChildJobReader
	retryChildWakes := func(ctx context.Context) error {
		if read == nil {
			return goals.RetryChildJobWakes(ctx, lifetime, store, selectRoute)
		}
		return goals.ReconcileChildJobs(ctx, lifetime, store, read, selectRoute)
	}
	if jobs == nil {
		return recoverContinuations, retryChildWakes, retryNeeded
	}
	jobs.SetAdmissionLink(goalChildJobLink(goals, log))
	observeEnd := func(job seam.JobRecord) {
		ctx, cancel := context.WithTimeout(lifetime, goalChildJobTimeout)
		defer cancel()
		if err := goals.ObserveChildJobTerminal(ctx, lifetime, store, job, selectRoute); err != nil && lifetime.Err() == nil {
			log.Warn("goal child job terminal observation failed", "effect", "goal_not_advanced_by_that_job_result", "module", "goals", "job_id", job.JobID,
				"job_attempt_id", job.JobAttemptID, "outcome", job.Outcome, "cause", err.Error())
			select {
			case retryNeeded <- struct{}{}:
			default:
			}
		}
	}
	jobs.SetTerminalObserver(observeEnd)
	goals.SetCommandJobTagging(observeEnd)
	// While paused, the saved command child stays outstanding. Recheck it
	// after an explicit resume even if no other job finishes in this process.
	goals.SetChildJobRetry(func() {
		select {
		case retryNeeded <- struct{}{}:
		default:
		}
	})
	read = func(ctx context.Context, target seam.JobTarget) (seam.JobRecord, bool, error) {
		record, err := jobs.Store.Get(ctx, target)
		var coded interface{ JobErrorCode() seam.Code }
		if errors.As(err, &coded) && coded.JobErrorCode() == seam.CodeJobMissing {
			return seam.JobRecord{}, false, nil
		}
		return record, err == nil, err
	}
	jobs.SetMovedLink(goalMovedJobLink(goals, read, observeEnd, log))
	return func(ctx context.Context) error {
		if err := goals.ReconcileWorkingChildJobs(ctx, lifetime, store, read, selectRoute); err != nil && ctx.Err() == nil {
			log.Warn("goal child job reconciliation incomplete", "module", "goals", "cause", err.Error())
		}
		return recoverContinuations(ctx)
	}, retryChildWakes, retryNeeded
}

// goalMovedJobLink makes a foreground command that was moved to the background
// child work of the goal its tool call ran under, the same as a job started in
// the background, so the goal waits for its result instead of continuing at
// once (gormlin_bugs:254, ruling gormlin:184: a goal is not poked while its own
// work runs). The goal is the one the job's producing operation ran under;
// an operation with no goal links nothing. A job that ended before the link
// landed is handed to the end observer here, so its goal is not left waiting.
func goalMovedJobLink(goals *goalruntime.Runtime, read goalruntime.ChildJobReader, observeEnd func(seam.JobRecord), log *slog.Logger) jobcontrol.MovedLink {
	return func(ctx context.Context, job seam.JobRecord) error {
		if job.Producer.OperationID == "" {
			return nil
		}
		linked, found, err := goals.LinkGoalChildJobToParentOperation(ctx, job.Producer.OperationID, job.JobTarget)
		if err != nil || !found {
			return err
		}
		log.Info("moved job linked to its goal", "module", "goals", "receipt", true, "goal_id", linked.GoalID,
			"goal_revision", linked.GoalRevision, "job_id", job.JobID, "job_attempt_id", job.JobAttemptID,
			"parent_operation_id", job.Producer.OperationID, "effect", "the goal waits for this job's result before it continues")
		current, ok, err := read(ctx, job.JobTarget)
		if err != nil {
			return fmt.Errorf("read moved job after linking: %w", err)
		}
		if ok && current.State == seam.JobTerminal {
			observeEnd(current)
		}
		return nil
	}
}

// goalChildJobLink links a background job by spawn_agent's rule: only a tool
// call whose accepted operation runs under a goal snapshot links, to that exact
// parent operation and the goal revision it captured (or was adopted at, when
// the same operation created the goal earlier in the turn).
//
// A held goal takes no new work, but the turn it was held in goes on, and its
// commands run outside the goal: the goal does not wait for them, list them or
// stop them (gormlin_bugs:776). The one refusal left is a worker of a goal that
// ended: Stop is taking that worker down, and its command would outlive it.
func goalChildJobLink(goals *goalruntime.Runtime, log *slog.Logger) jobcontrol.AdmissionLink {
	return func(ctx context.Context, job seam.JobRecord) error {
		goal, err := tools.CurrentGoalExecution(ctx, tools.ExecutionContextFrom(ctx), goals)
		if err != nil || goal == nil {
			return err
		}
		if goal.OperationID != job.Producer.OperationID {
			return fmt.Errorf("background job operation %s differs from the goal-bound tool call operation", job.Producer.OperationID)
		}
		linked, found, err := goals.LinkGoalChildJobToParentOperation(ctx, goal.OperationID, job.JobTarget)
		if _, state, held := seam.GoalNotActiveOf(err); held {
			if goal.WorkRole == "delegated" && (state == seam.GoalStopped || state == seam.GoalCompleted) {
				return err
			}
			log.Info("background command started outside its held goal", "module", "goals", "receipt", true, "goal_id", goal.GoalID,
				"goal_state", state, "job_id", job.JobID, "parent_operation_id", goal.OperationID, "effect", "the goal does not wait for this job or stop it")
			return nil
		}
		if err != nil || !found {
			return err
		}
		if linked.GoalID != goal.GoalID || linked.GoalRevision != goal.GoalRevision || linked.StandingAgentID != goal.StandingAgentID {
			return errors.New("job goal inheritance differs from the accepted parent snapshot")
		}
		return nil
	}
}
