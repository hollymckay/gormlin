package jobs

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const detachAction = "detach"

// TransferWaiter hands a foreground job's result delivery to the parent's
// inbox: the waiter becomes transferred in the job file, so the parent is
// still told if Gormlin stops before the job ends. The replay lookup reads
// only this job's own action journal. A job already moved, ended or decided
// returns its disposition (Refusal, or a completed_before_detach action) as a
// success; nothing is recorded for it.
func (s *Store) TransferWaiter(ctx context.Context, command seam.JobDetachCommand, owner seam.HostProcessIdentity) (seam.JobDetachAdmission, error) {
	ctx, flush := actionNoticeContext(ctx)
	defer flush()
	if err := validateDetach(command); err != nil {
		return seam.JobDetachAdmission{}, err
	}
	arrived := time.Now()
	finish, err := s.beginMutation(ctx, command.Target.JobID)
	if err != nil {
		return seam.JobDetachAdmission{}, err
	}
	waited := time.Since(arrived)
	defer s.unlockMutation(finish)
	looked := time.Now()
	b, prior, exists, committed, err := s.lockActionLookup(ctx, command.Target.JobTarget, command.CommandID, foregroundAction)
	if err != nil {
		return seam.JobDetachAdmission{}, err
	}
	lookupMS := time.Since(looked).Milliseconds()
	job := b.Record
	if job.Producer.PrincipalID != "" && job.Producer.PrincipalID != command.Actor.Endpoint.PrincipalID {
		return seam.JobDetachAdmission{}, jobErr(seam.CodeJobDenied, "detach actor is not the job's principal")
	}
	if exists {
		if prior.Receipt.Action != detachAction || prior.Receipt.Waiter == nil || *prior.Receipt.Waiter != command.Target ||
			!sameActionActor(prior.Receipt.Actor, command.Actor) {
			return seam.JobDetachAdmission{}, jobErr(seam.CodeJobConflict, "detach command identity was reused with different content")
		}
		if committed {
			waiter, waiterErr := waiterOf(b, command.Target.WaiterID)
			if waiterErr != nil {
				return seam.JobDetachAdmission{}, waiterErr
			}
			return seam.JobDetachAdmission{Job: job, Waiter: waiter, Action: s.observeActionReplay(job.JobTarget, prior)}, nil
		}
	}
	if b.archivedHome {
		waiter, err := waiterOf(b, command.Target.WaiterID)
		if err != nil {
			return seam.JobDetachAdmission{}, err
		}
		action := newDetachAction(command, job, seam.JobActionCompletedBeforeDetach, "terminal_before_detach")
		s.afterMutation(func() {
			s.log.Info("archived foreground move already ended", "job_id", job.JobID, "command_id", command.CommandID)
		})
		return seam.JobDetachAdmission{Job: job, Waiter: waiter, Action: action}, nil
	}
	uncertainties, err := s.actionIdentityUncertainties(job.JobTarget)
	if err != nil {
		return seam.JobDetachAdmission{}, err
	}
	waiter, err := waiterOf(b, command.Target.WaiterID)
	if err != nil {
		return seam.JobDetachAdmission{}, err
	}
	if job.State == seam.JobTerminal || waiter.State == seam.JobWaiterTerminal {
		action := newDetachAction(command, job, seam.JobActionCompletedBeforeDetach, "terminal_before_detach")
		action.Receipt.ReplayIdentityUncertainties = uncertainties
		if err = s.commitAction(ctx, &b, action); err != nil {
			return seam.JobDetachAdmission{}, err
		}
		return seam.JobDetachAdmission{Job: job, Waiter: waiter, Action: action}, nil
	}
	if refusal := detachRefusal(job, waiter); refusal != "" {
		// Another move, the deadline, the turn stop, a cancel or shutdown was
		// recorded first by this same writer: that outcome stands and this move
		// changes nothing.
		decision := decidedFirst(job, &waiter)
		s.afterMutation(func() {
			s.log.Info("foreground move refused", "receipt", true, "job_id", job.JobID, "job_attempt_id", job.JobAttemptID, "waiter_id", waiter.WaiterID,
				"command_id", command.CommandID, "decision", decision, "refusal", refusal, "moved_by", waiter.TransferCommandID)
		})
		return seam.JobDetachAdmission{Job: job, Waiter: waiter, Refusal: refusal}, nil
	}
	if waiter.State != seam.JobWaiterAttached {
		// Not attached, not moved, not terminal: nothing to move. Say what it is.
		s.afterMutation(func() {
			s.log.Info("foreground move found nothing to move", "receipt", true, "job_id", job.JobID,
				"waiter_id", waiter.WaiterID, "command_id", command.CommandID, "waiter_state", waiter.State, "decision", "already_decided")
		})
		return seam.JobDetachAdmission{Job: job, Waiter: waiter, Refusal: seam.JobDetachRefusedMoved}, nil
	}
	// The watcher may still be waiting for this writer. Only a transfer
	// strictly before the deadline can end it. Decide at the same instant
	// we record, after replay, terminal and all earlier winners above.
	action := newDetachAction(command, job, seam.JobActionDetached, "waiter_transferred")
	transferredAt := now()
	if !waiter.ExecutionDeadline.IsZero() && !transferredAt.Before(waiter.ExecutionDeadline) {
		s.afterMutation(func() {
			s.log.Info("foreground move refused", "receipt", true, "job_id", job.JobID, "job_attempt_id", job.JobAttemptID, "waiter_id", waiter.WaiterID,
				"command_id", command.CommandID, "decision", "deadline_elapsed_before_transfer", "refusal", seam.JobDetachRefusedDeadline,
				"execution_deadline", waiter.ExecutionDeadline, "checked_at", transferredAt, "effect", "no transfer was recorded")
		})
		return seam.JobDetachAdmission{Job: job, Waiter: waiter, Refusal: seam.JobDetachRefusedDeadline}, nil
	}
	action.Receipt.ReplayIdentityUncertainties = uncertainties
	waiter.State, waiter.TransferCommandID, waiter.TransferReceiptID = seam.JobWaiterTransferred, command.CommandID, seam.NewOpaqueID()
	waiter.TransferredAt, waiter.Revision = transferredAt, waiter.Revision+1
	action.Receipt.ReceiptID = waiter.TransferReceiptID
	b.Waiter = &waiter
	wrote := time.Now()
	if err = s.commitAction(ctx, &b, action); err != nil {
		return seam.JobDetachAdmission{}, err
	}
	recordMS := time.Since(wrote).Milliseconds()
	s.afterMutation(func() {
		s.log.Info("foreground waiter transferred", "job_id", job.JobID, "job_attempt_id", job.JobAttemptID, "waiter_id", waiter.WaiterID, "command_id", command.CommandID,
			"wait_ms", waited.Milliseconds(), "lookup_ms", lookupMS, "record_ms", recordMS)
	})
	return seam.JobDetachAdmission{Job: job, Waiter: waiter, Action: action}, nil
}

// detachRefusal names what already decided a job that is not yet terminal. A
// waiter already moved by another command keeps that move.
func detachRefusal(job seam.JobRecord, waiter seam.JobWaiter) seam.JobDetachRefusal {
	switch {
	case waiter.State == seam.JobWaiterTransferred:
		return seam.JobDetachRefusedMoved
	case job.ShutdownRequested:
		return seam.JobDetachRefusedShutdown
	case job.CancelRequested && waiter.FenceReason == seam.JobFenceExecutionDeadline:
		return seam.JobDetachRefusedDeadline
	case job.CancelRequested:
		return seam.JobDetachRefusedCancel
	}
	return ""
}

func validateDetach(command seam.JobDetachCommand) error {
	if err := validateWaiterIdentity(command.Target.JobWaiterIdentity); err != nil {
		return err
	}
	if command.CommandID == "" || command.Actor.Endpoint.PrincipalID == "" || command.Actor.Endpoint.HostID == "" {
		return jobErr(seam.CodeJobInvalid, "detach command identity is incomplete")
	}
	return nil
}

func newDetachAction(command seam.JobDetachCommand, job seam.JobRecord, state seam.JobActionState, reason string) seam.JobAction {
	created := now()
	return seam.JobAction{Receipt: seam.JobActionReceipt{JobTarget: job.JobTarget, Action: detachAction, Waiter: &command.Target, CommandID: command.CommandID, ReceiptID: seam.NewOpaqueID(), ActionOperationID: seam.NewOpaqueID(), TraceID: seam.NewOpaqueID(), Actor: command.Actor, ExpectedRevision: command.Target.Revision, AdmittedRevision: job.ControlRevision, CreatedAt: created}, State: state, ReasonCode: reason, UpdatedAt: created}
}
