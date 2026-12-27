package jobcontrol

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// AdmissionLink runs after a background job's intent is durable and before its
// process is launched, so the job's provenance (its goal) is recorded before it
// has any effect. An error refuses the launch: the job settles failed with no
// process and Start returns the error.
type AdmissionLink func(context.Context, seam.JobRecord) error

// TerminalObserver is told of each background job that reaches its terminal
// record, including one moved to the background (a foreground job's caller
// still waiting gets its own result). It runs on its
// own goroutine, which Close waits for; it must bound its own work.
type TerminalObserver func(seam.JobRecord)

// MovedLink runs once a foreground job has been moved to the background (the
// operator's Background button, or a worker detach). The job is already
// running, so the link cannot refuse it: an error is logged and the move stands.
// It gives a moved job the provenance a job started in the background gets from
// AdmissionLink (its goal), so the goal waits for it instead of continuing.
type MovedLink func(context.Context, seam.JobRecord) error

// InputWaiting reports whether a message for the agent of this operation waits
// to be read. A foreground command moves to the background for it, also one
// that started after the message came.
type InputWaiting func(operation seam.OpaqueID) bool

// SetInputWaiting installs the check; it is asked while a foreground call waits.
func (a *Authority) SetInputWaiting(waiting InputWaiting) { a.input.Store(&waiting) }

func (a *Authority) moveForInput(ctx context.Context, actor seam.JobControlActor, waiter seam.JobWaiter, e *execution) bool {
	waiting := a.input.Load()
	if waiting == nil || !(*waiting)(e.job.Producer.OperationID) {
		return false
	}
	admission, err := a.Detach(ctx, seam.JobDetachCommand{CommandID: seam.NewOpaqueID(), Target: waiter.JobWaiterTarget, Actor: actor})
	fields := []any{"receipt", true, "job_id", e.job.JobID, "operation_id", e.job.Producer.OperationID, "waiter_id", waiter.WaiterID}
	disposition := moveDisposition(admission)
	if err != nil {
		a.Logger.Warn("foreground move for a waiting message failed", append(fields, "cause", err.Error(), "effect", "the message waits for the command to end")...)
	} else if disposition == "moved_to_background" {
		a.Logger.Info("foreground moved to background: a message waits for the agent", fields...)
	} else {
		// A nil error is not a move: the job was already in the background, had
		// ended, or a fast fence owns it. The job stays a foreground job.
		a.Logger.Info("foreground move for a waiting message did not move the job",
			append(fields, "disposition", disposition, "effect", "the job stays a foreground job")...)
	}
	return true
}

// SetMovedLink installs the moved-job link; nil removes it.
func (a *Authority) SetMovedLink(link MovedLink) {
	if link == nil {
		a.moved.Store(nil)
		return
	}
	a.moved.Store(&link)
}

// linkMoved runs the moved-job link after a transfer was recorded.
func (a *Authority) linkMoved(ctx context.Context, job seam.JobRecord) {
	link := a.moved.Load()
	if link == nil {
		return
	}
	if err := (*link)(context.WithoutCancel(ctx), job); err != nil {
		a.Logger.Warn("moved job not linked to its goal", "receipt", true, "job_id", job.JobID, "job_attempt_id", job.JobAttemptID,
			"operation_id", job.Producer.OperationID, "cause", err.Error(),
			"effect", "the job keeps running in the background; its goal does not wait for it")
	}
}

// SetAdmissionLink installs the background-job admission link; nil removes it.
func (a *Authority) SetAdmissionLink(link AdmissionLink) {
	if link == nil {
		a.link.Store(nil)
		return
	}
	a.link.Store(&link)
}

// SetTerminalObserver installs the terminal observer; nil removes it. A job
// that ends while none is installed, or while the owner is closing, is left to
// the observer's own restart pass over the job files.
func (a *Authority) SetTerminalObserver(observe TerminalObserver) {
	if observe == nil {
		a.terminal.Store(nil)
		return
	}
	a.terminal.Store(&observe)
}

// linkAdmitted runs the admission link for a just-admitted job. The caller
// holds admitMu for reading.
func (a *Authority) linkAdmitted(ctx context.Context, job seam.JobRecord) error {
	link := a.link.Load()
	if link == nil {
		return nil
	}
	err := (*link)(ctx, job)
	if err == nil {
		return nil
	}
	a.Logger.Warn("job launch refused by admission link", "receipt", true, "job_id", job.JobID,
		"job_attempt_id", job.JobAttemptID, "operation_id", job.Producer.OperationID,
		"tool_call_id", job.Producer.ToolCallID, "cause", err.Error(), "effect", "job settled failed; no process created")
	settleCtx, cancel := durableContext()
	settled, settleErr := a.Store.Settle(settleCtx, job.JobTarget, a.Owner, seam.JobSettlement{Outcome: seam.JobFailed,
		ReasonCode: "admission_link_refused", NoProcessCreated: true, Cause: err.Error()})
	cancel()
	if settleErr != nil {
		// The record stays accepted and is never launched; restart recovery
		// settles it once this owner is gone.
		a.recordError(&execution{job: job}, "persist_link_refusal", settleErr)
		return err
	}
	a.finishActions(settled)
	return err
}

// observeTerminal hands a background job's terminal record to the installed
// observer. Restart recovery cannot tell a foreground record apart and passes
// every record it settles.
func (a *Authority) observeTerminal(job seam.JobRecord, foreground bool) {
	observe := a.terminal.Load()
	if observe == nil || foreground || job.State != seam.JobTerminal {
		return
	}
	a.admitMu.RLock()
	defer a.admitMu.RUnlock()
	if a.closing.Load() {
		a.Logger.Info("job terminal observation left to restart", "job_id", job.JobID,
			"job_attempt_id", job.JobAttemptID, "outcome", job.Outcome, "reason", "owner_closing")
		return
	}
	// Close sets closing before it waits on controls, so this Add precedes it.
	a.controls.Add(1)
	go func() {
		defer a.controls.Done()
		(*observe)(job)
	}()
}
