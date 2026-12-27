package jobcontrol

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (a *Authority) QualifyJobProducer(ctx context.Context, p seam.JobProducer) (seam.JobProducer, seam.JobParent, error) {
	if a.Sources == nil {
		return p, seam.JobParent{}, problem(seam.CodeJobDenied, "foreground job source authority is unavailable")
	}
	return a.Sources.QualifyJobProducer(ctx, p)
}
func (a *Authority) QualifyJobActor(ctx context.Context, actor seam.JobControlActor) (seam.JobControlActor, error) {
	if a.Sources != nil {
		return a.Sources.QualifyJobActor(ctx, actor)
	}
	return actor, nil
}

func (a *Authority) StartForeground(ctx, parentLifetime context.Context, intent seam.JobStartIntent, spec seam.JobProcessSpec, foreground seam.JobForegroundIntent) (seam.JobForegroundAdmission, error) {
	repo, ok := a.Store.(seam.ForegroundJobRepository)
	// A zero ExecutionDeadline means no time limit: only an explicit
	// timeout_seconds or the parent's own deadline sets one.
	if !ok || parentLifetime == nil {
		return seam.JobForegroundAdmission{}, problem(seam.CodeJobInvalid, "foreground job authority and parent lifetime are required")
	}
	producer, parent, err := a.QualifyJobProducer(ctx, intent.Producer)
	if err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	if !compatibleJobParent(parent, foreground.Parent) {
		return seam.JobForegroundAdmission{}, problem(seam.CodeJobConflict, "foreground parent differs from the accepted source")
	}
	intent.Producer = producer
	if err := validateProducer(producer); err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	intent.Owner = a.Owner
	intent.Command.Executable, intent.Command.ResolvedWorkdir = spec.Executable, spec.Workdir
	intent.LaunchTemp = spec.TempDir
	intent.Command.Argv = append([]string(nil), spec.Args...)
	spec.Args, spec.Env = append([]string(nil), spec.Args...), cloneEnv(spec.Env)
	a.admitMu.RLock()
	defer a.admitMu.RUnlock()
	if a.closing.Load() {
		return seam.JobForegroundAdmission{}, problem(seam.CodeJobDenied, "command-job owner is shutting down")
	}
	a.starting.Add(1)
	defer a.starting.Add(-1)
	admission, err := repo.AdmitForeground(ctx, intent, foreground)
	if err != nil {
		return admission, err
	}
	launchCtx, cancel := context.WithCancel(context.Background())
	e := &execution{job: admission.Job, launchCancel: cancel, ready: make(chan struct{}), done: make(chan struct{}), transferred: make(chan struct{}),
		waiter: admission.Waiter.JobWaiterIdentity, executionDeadline: admission.Waiter.ExecutionDeadline}
	a.mu.Lock()
	a.live[e.job.JobTarget] = e
	a.wg.Add(1)
	a.controls.Add(1)
	a.mu.Unlock()
	go a.run(launchCtx, e, spec)
	go a.watchForeground(parentLifetime, e, admission.Waiter)
	a.Logger.Info("foreground job admitted", "receipt", true, "job_id", e.job.JobID,
		"job_attempt_id", e.job.JobAttemptID, "operation_id", producer.OperationID,
		"usage_attempt_id", producer.UsageAttemptID, "waiter_id", admission.Waiter.WaiterID,
		"execution_deadline", admission.Waiter.ExecutionDeadline, "time_limit", !admission.Waiter.ExecutionDeadline.IsZero())
	return admission, nil
}

// Match TransferWaiter: a recorded principal must match the qualified
// actor, but that principal can act from any host.
func foregroundPrincipalAllows(producer, actor seam.OpaqueID) bool {
	return producer == "" || producer == actor
}

func (a *Authority) WaitForeground(ctx context.Context, actor seam.JobControlActor, target seam.JobWaiterIdentity) (seam.JobForegroundResult, error) {
	repo, ok := a.Store.(seam.ForegroundJobRepository)
	if !ok {
		return seam.JobForegroundResult{}, problem(seam.CodeJobDenied, "foreground waiters are unavailable")
	}
	actor, err := a.QualifyJobActor(ctx, actor)
	if err != nil {
		return seam.JobForegroundResult{}, err
	}
	job, err := a.Store.Get(ctx, target.JobTarget)
	if err != nil {
		return seam.JobForegroundResult{}, err
	}
	if !foregroundPrincipalAllows(job.Producer.PrincipalID, actor.Endpoint.PrincipalID) {
		a.Logger.Warn("foreground wait refused", "receipt", true, "job_id", target.JobID, "waiter_id", target.WaiterID,
			"decision", "principal_denied", "effect", "no waiter was read")
		return seam.JobForegroundResult{}, problem(seam.CodeJobMissing, "job target was not found")
	}
	// The single quota attempt is independent of moveTried. Keep the exact
	// execution through the reread: its fast fence may not be durable yet.
	ownerDone, moveTried := false, false
	var quotaExecution *execution
	var observedQuota *seam.JobOutputCoverage
	var quotaErr error
	batch := batchMove{done: seam.BatchFirstDone(ctx)}
	poll := time.NewTicker(rootExitPoll)
	defer poll.Stop()
	for {
		waiter, err := repo.ReadWaiter(ctx, target)
		if err != nil {
			if quotaExecution != nil {
				quotaErr = quotaExecution.quotaFenceError("", quotaErr)
				err = a.quotaRereadFailed(ctx, target, "waiter", quotaErr, err)
			}
			return seam.JobForegroundResult{}, err
		}
		if waiter.State != seam.JobWaiterAttached || job.State == seam.JobTerminal {
			status, err := a.Status(ctx, actor, target.JobTarget)
			if err != nil && quotaExecution != nil {
				quotaErr = withQuotaFence(quotaErr, waiter.FenceReason)
				err = a.quotaRereadFailed(ctx, target, "status", quotaErr, err)
			}
			// Inspect can fail independently of the waiter. Keep the loss we
			// observed separate from this status and its output availability.
			return seam.JobForegroundResult{Status: status, Waiter: waiter, ObservedQuota: observedQuota}, err
		}
		if quotaExecution != nil {
			// After an attempted move the call never goes back to waiting, even
			// on a typed refusal: nothing is promised to settle the waiter.
			quotaErr = quotaExecution.quotaFenceError(waiter.FenceReason, quotaErr)
			return seam.JobForegroundResult{}, a.quotaMoveUnsettled(ctx, target, waiter, quotaErr)
		}
		e := a.lookup(target.JobTarget)
		if e == nil || ownerDone {
			return seam.JobForegroundResult{}, problem(seam.CodeJobDenied, "foreground owner unavailable; inspect retained recovery state")
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return seam.JobForegroundResult{}, ctx.Err()
			case <-e.done:
				ownerDone = true
				break wait
			case <-e.transferred:
				break wait
			case <-poll.C:
				// select may pick a ready tick over a ready Done: a cancelled
				// call must not claim a move, or its fence loses kill-first.
				if err := ctx.Err(); err != nil {
					return seam.JobForegroundResult{}, err
				}
				// An explicit timeout can expire with the caller still live. Leave
				// the claim to watchForeground, even if its timer hasn't run yet.
				if deadline := waiter.ExecutionDeadline; !deadline.IsZero() && !time.Now().Before(deadline) {
					poll.Stop()
					a.Logger.Info("foreground moves skipped", "receipt", true, "job_id", target.JobID,
						"job_attempt_id", target.JobAttemptID, "waiter_id", target.WaiterID, "execution_deadline", deadline,
						"decision", "execution_deadline_reached", "effect", "waiting for the foreground outcome")
					continue
				}
				// The job's own output quota dropped bytes: one move attempt, then
				// the durable waiter is reread above before anything else is
				// decided: settled (moved, ended, fenced) returns that status,
				// still attached ends the wait with the move's answer.
				if coverage, err := a.moveForQuota(ctx, actor, waiter, e); err != nil {
					quotaExecution, observedQuota, quotaErr = e, coverage, err
					break wait
				}
				// Move, don't block: root gone with descendants alive past the
				// grace, a message waits, or the other calls of the batch are done.
				if !moveTried && (a.moveRootExited(ctx, actor, waiter, e) ||
					a.moveForInput(ctx, actor, waiter, e) || a.moveForBatch(ctx, actor, waiter, e, &batch)) {
					moveTried = true
					break wait
				}
			}
		}
	}
}

func (a *Authority) ListForeground(ctx context.Context, actor seam.JobControlActor, operation seam.OpaqueID) ([]seam.JobWaiter, error) {
	repo, ok := a.Store.(seam.ForegroundJobRepository)
	if !ok {
		return nil, problem(seam.CodeJobDenied, "foreground waiters are unavailable")
	}
	actor, err := a.QualifyJobActor(ctx, actor)
	if err != nil {
		return nil, err
	}
	if operation == "" {
		return nil, problem(seam.CodeJobInvalid, "exact source operation is required")
	}
	waiters, err := repo.ListWaiters(ctx, actor.Endpoint.PrincipalID, operation)
	if err != nil {
		return nil, err
	}
	visible := make([]seam.JobWaiter, 0, len(waiters))
	for _, waiter := range waiters {
		job, err := a.Store.Get(ctx, waiter.JobTarget)
		if err != nil {
			return nil, err
		}
		if foregroundPrincipalAllows(job.Producer.PrincipalID, actor.Endpoint.PrincipalID) {
			visible = append(visible, waiter)
		}
	}
	return visible, nil
}

func (a *Authority) Detach(ctx context.Context, command seam.JobDetachCommand) (seam.JobDetachAdmission, error) {
	repo, ok := a.Store.(seam.ForegroundJobRepository)
	if !ok {
		return seam.JobDetachAdmission{}, problem(seam.CodeJobDenied, "foreground transfer is unavailable")
	}
	arrived := time.Now()
	actor, err := a.QualifyJobActor(ctx, command.Actor)
	if err != nil {
		return seam.JobDetachAdmission{}, err
	}
	command.Actor = actor
	if a.closing.Load() {
		a.Logger.Info("foreground move not applied", "receipt", true, "job_id", command.Target.JobID, "command_id", command.CommandID,
			"decision", "owner_closing", "effect", "shutdown settles the job's result delivery itself")
		return seam.JobDetachAdmission{}, problem(seam.CodeJobDenied, "command-job owner is shutting down")
	}
	// Check the qualified principal before observing the waiter or claiming
	// the execution. The writer independently rechecks it, including on replay.
	e, refusal, err := a.detachGate(ctx, repo, command)
	if err != nil || refusal != "" {
		return seam.JobDetachAdmission{Refusal: refusal}, err
	}
	admission, err := repo.TransferWaiter(ctx, command, a.Owner)
	if err != nil {
		return admission, err
	}
	if admission.Waiter.TransferReceiptID != "" {
		if e != nil && e.transferred != nil {
			e.transferOnce.Do(func() { close(e.transferred) })
		}
		a.linkMoved(ctx, admission.Job)
	}
	a.Logger.Info("foreground transfer observed", "receipt", true, "job_id", admission.Job.JobID,
		"job_attempt_id", admission.Job.JobAttemptID, "waiter_id", admission.Waiter.WaiterID,
		"command_id", command.CommandID, "action_state", admission.Action.State, "refusal", admission.Refusal,
		"disposition", moveDisposition(admission), "execution_deadline_ended", admission.Waiter.TransferReceiptID != "",
		"total_ms", time.Since(arrived).Milliseconds())
	return admission, nil
}

// Parent cancellation and the absolute execution deadline are separate signals,
// and a transfer ends both. Once a move has claimed the execution, a fence
// must go through the writer before acting so it cannot kill a moved job.
func (a *Authority) watchForeground(parent context.Context, e *execution, waiter seam.JobWaiter) {
	defer a.controls.Done()
	// No deadline, no timer: the job runs until it ends, moves or is stopped.
	var deadline <-chan time.Time
	if !waiter.ExecutionDeadline.IsZero() {
		timer := time.NewTimer(time.Until(waiter.ExecutionDeadline))
		defer timer.Stop()
		deadline = timer.C
	}
	parentDone := parent.Done()
	for {
		select {
		case <-e.done:
			return
		case <-e.transferred:
			a.Logger.Info("foreground execution deadline ended", "receipt", true, "job_id", e.job.JobID,
				"waiter_id", waiter.WaiterID, "cause", "moved_to_background", "deadline_was", waiter.ExecutionDeadline)
			return
		case <-parentDone:
			parentDone = nil
			a.fenceForeground(e, waiter.JobWaiterIdentity, seam.JobFenceParentCancelled)
		case <-deadline:
			a.fenceForeground(e, waiter.JobWaiterIdentity, seam.JobFenceExecutionDeadline)
			return
		}
	}
}

var _ seam.ForegroundCommandJobs = (*Authority)(nil)
var _ seam.JobSourceAuthority = (*Authority)(nil)
