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

// ChildJobReader reads one command job's record for the restart pass; found
// is false when the job file no longer exists.
type ChildJobReader func(context.Context, seam.JobTarget) (seam.JobRecord, bool, error)

// SetChildJobRetry connects explicit resume to the owner's coalesced wake signal.
func (r *Runtime) SetChildJobRetry(retry func()) { r.retryChildJobs = retry }

func (r *Runtime) LinkGoalChildJobToParentOperation(ctx context.Context, parent seam.OpaqueID, job seam.JobTarget) (seam.GoalExecutionSnapshot, bool, error) {
	return r.store.LinkGoalChildJobToParentOperation(ctx, parent, job)
}

// ObserveChildJobTerminal records a goal-linked command job's terminal state
// on its child record. When the goal was parked on child work it continues
// once, through the goal command boundary keyed by the job id: the first
// decision for a boundary stands, so a repeated observation admits nothing new.
func (r *Runtime) ObserveChildJobTerminal(ctx, lifetime context.Context, store commandBoundaryStore, job seam.JobRecord, selectCurrent GoalContinuationSelection) error {
	if r == nil || r.store == nil || job.State != seam.JobTerminal {
		return fmt.Errorf("goal child job observation lacks a terminal job")
	}
	return r.recordChildJob(ctx, lifetime, store, job.JobTarget, childJobState(job.Outcome), job.UpdatedAt, selectCurrent, true)
}

// ReconcileChildJobs resolves goal-linked command jobs that ended while no
// terminal observer was composed. Jobs recovery settles a job interrupted by a
// restart before goals are composed, so its child record is resolved here. A
// A missing or unreadable job remains unresolved; absence does not prove its
// terminal outcome. A running job is left to the terminal observer.
func (r *Runtime) ReconcileChildJobs(ctx, lifetime context.Context, store commandBoundaryStore, read ChildJobReader, selectCurrent GoalContinuationSelection) error {
	if r == nil || r.store == nil || read == nil {
		return fmt.Errorf("cannot check child jobs: the goal store or job reader is unavailable")
	}
	return r.reconcileTargets(ctx, lifetime, store, read, selectCurrent, r.store.OutstandingChildJobs)
}
func (r *Runtime) ReconcileWorkingChildJobs(ctx, lifetime context.Context, store commandBoundaryStore, read ChildJobReader, selectCurrent GoalContinuationSelection) error {
	return r.reconcileTargets(ctx, lifetime, store, read, selectCurrent, r.store.WorkingChildJobs)
}
func (r *Runtime) reconcileTargets(ctx, lifetime context.Context, store commandBoundaryStore, read ChildJobReader, selectCurrent GoalContinuationSelection, list func(context.Context) ([]seam.JobTarget, error)) error {
	targets, err := list(ctx)
	if err != nil {
		return err
	}
	var failures error
	resolved, running, missing := 0, 0, 0
	for _, target := range targets {
		job, found, readErr := read(ctx, target)
		if readErr != nil {
			failures = errors.Join(failures, readErr)
			continue
		}
		var state string
		var at time.Time
		switch {
		case !found:
			missing++
			failures = errors.Join(failures, fmt.Errorf("goal child job %s attempt %s has no retained outcome; keep the goal's child work unresolved", target.JobID, target.JobAttemptID))
			continue
		case job.State != seam.JobTerminal:
			running++
			continue
		default:
			state, at = childJobState(job.Outcome), job.UpdatedAt
		}
		if recordErr := r.recordChildJob(ctx, lifetime, store, target, state, at, selectCurrent, false); recordErr != nil {
			failures = errors.Join(failures, recordErr)
			continue
		}
		resolved++
	}
	slog.Default().Info("goal child jobs reconciled", "module", "goals", "receipt", true, "inspected", len(targets),
		"resolved", resolved, "running", running, "missing", missing, "failed", len(targets)-resolved-running)
	return errors.Join(failures, r.recoverChildJobWakes(ctx, lifetime, store, selectCurrent))
}

func (r *Runtime) recordChildJob(ctx, lifetime context.Context, store commandBoundaryStore, target seam.JobTarget, state string, at time.Time, selectCurrent GoalContinuationSelection, live bool) error {
	finish, coalesced, err := r.store.TryBeginChildJobObservation(ctx, target, state)
	if err != nil {
		return err
	}
	if coalesced {
		slog.Default().Debug("goal child job observation coalesced", "module", "goals", "job_id", target.JobID, "job_attempt_id", target.JobAttemptID, "state", state, "effect", "durable disposition remains owned by the active observer and recovery")
		return nil
	}
	var notifyGoal seam.OpaqueID
	defer func() {
		finish()
		if notifyGoal != "" {
			r.notifyAccountingChange(ctx, notifyGoal)
		}
	}()
	outcome, found, err := r.store.RecordGoalChildJobOutcome(ctx, target, state, at)
	if err != nil || !found || !outcome.Recorded {
		return err
	}
	// Recovering a command outcome isn't new usage. Do not refresh an
	// ended parent's saved completion snapshot as a side effect of boot.
	if live {
		notifyGoal = outcome.GoalID
	}
	if !outcome.Continue {
		return nil
	}
	if err = r.store.StartChildJobWake(ctx, outcome.GoalID, target); err != nil {
		return err
	}
	if err = r.wakeForChildJob(ctx, lifetime, store, outcome, target.JobID, selectCurrent); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		return errors.Join(err, r.store.RecordChildJobContinuationFailure(recordCtx, outcome.GoalID, target.JobID, err.Error()))
	}
	return r.store.FinishChildJobWake(ctx, outcome.GoalID, target)
}

func (r *Runtime) wakeForChildJob(ctx, lifetime context.Context, store commandBoundaryStore, outcome goals.ChildJobOutcome, job seam.OpaqueID, selectCurrent GoalContinuationSelection) error {
	if store == nil || selectCurrent == nil {
		return fmt.Errorf("goal child job wake lacks the conversation store or current selection")
	}
	page, err := r.ReadBoundaryGoal(ctx, seam.GoalReadQuery{GoalID: outcome.GoalID, PrincipalID: outcome.PrincipalID, Limit: 1})
	if err != nil {
		return err
	}
	if len(page.Goals) != 1 {
		return fmt.Errorf("goal child job wake target is unavailable")
	}
	target := page.Goals[0].Target
	route, revision, err := selectCurrent(ctx, target)
	if err != nil {
		return err
	}
	receipt := seam.GoalReceipt{GoalID: outcome.GoalID, CommandID: job}
	caller := seam.GoalCommandContext{PrincipalID: outcome.PrincipalID, SourceConversationID: target.Current.ConversationID}
	return r.ObserveCommandBoundary(ctx, lifetime, store, receipt, caller, seam.WorkBindingIntent{}, &route, revision)
}

// conversationChildRefs keeps the delegated conversation children for the child
// stopper; command job children are cancelled through job control by
// endOutstandingWork, so they are taken out of this list. A goal that ends
// (stopped, superseded, completed) cancels every outstanding child; a held goal
// never reaches here.
func (r *Runtime) conversationChildRefs(ctx context.Context, goal seam.OpaqueID, refs []seam.GoalChildOriginReference) []seam.GoalChildOriginReference {
	out := append([]seam.GoalChildOriginReference(nil), refs...)
	jobs, err := r.store.ChildJobOrigins(ctx, goal)
	if err != nil {
		slog.Default().Warn("goal stop could not tell command job children apart", "module", "goals", "goal_id", goal, "cause", err.Error(), "effect", "stop treats all children as conversation children")
		return out
	}
	kept := out[:0]
	for _, ref := range out {
		if !jobs[ref.WorkOriginID] {
			kept = append(kept, ref)
		}
	}
	return kept
}

func childJobState(outcome seam.JobOutcome) string {
	switch outcome {
	case seam.JobSucceeded:
		return "completed"
	case seam.JobCancelled:
		return "canceled"
	case seam.JobInterrupted:
		return "interrupted"
	default:
		return "failed"
	}
}
