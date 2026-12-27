package jobs

import (
	"context"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

var _ seam.ForegroundJobRepository = (*Store)(nil)

// AdmitForeground writes the job file with its waiter, so the parent to tell
// is on disk before launch.
func (s *Store) AdmitForeground(ctx context.Context, intent seam.JobStartIntent, foreground seam.JobForegroundIntent) (seam.JobForegroundAdmission, error) {
	if err := validateIntent(intent); err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	if err := validateForeground(intent, foreground); err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	return s.admitWithWaiter(ctx, intent, &seam.JobWaiter{JobForegroundIntent: foreground, State: seam.JobWaiterAttached})
}

// AdmitBackground writes a background job's file with its waiter already
// transferred to parent, in the admission write itself: the job's result is
// owed to the conversation that started it and travels the same settle,
// outbox and wake path as a foreground job moved to the background. Admitting
// first and transferring after would lose the result of a job that ends
// before the transfer (gormlin_bugs:623: 1268 background jobs, 0 delivered).
func (s *Store) AdmitBackground(ctx context.Context, intent seam.JobStartIntent, parent seam.JobParent) (seam.JobForegroundAdmission, error) {
	if err := validateIntent(intent); err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	foreground := seam.JobForegroundIntent{Parent: parent}
	if err := validateForeground(intent, foreground); err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	return s.admitWithWaiter(ctx, intent, &seam.JobWaiter{JobForegroundIntent: foreground, State: seam.JobWaiterTransferred,
		TransferCommandID: seam.NewOpaqueID(), TransferReceiptID: seam.NewOpaqueID()})
}

func (s *Store) admitWithWaiter(ctx context.Context, intent seam.JobStartIntent, waiter *seam.JobWaiter) (seam.JobForegroundAdmission, error) {
	target := seam.JobTarget{JobID: seam.NewOpaqueID(), JobAttemptID: seam.NewOpaqueID()}
	finish, err := s.beginMutation(ctx, target.JobID)
	if err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	s.mu.Lock()
	defer s.unlockMutation(finish)
	record, err := s.admitLocked(intent, waiter, target)
	if err != nil {
		return seam.JobForegroundAdmission{}, err
	}
	return seam.JobForegroundAdmission{JobAdmission: seam.JobAdmission{Job: record}, Waiter: *waiter}, nil
}

func validateForeground(intent seam.JobStartIntent, foreground seam.JobForegroundIntent) error {
	p := foreground.Parent
	if p.OperationID == "" || p.CommandID == "" || p.UsageAttemptID == "" || p.Conversation.ConversationID == "" || p.Conversation.StandingAgentID == "" ||
		!validForegroundSelection(p) || p.ConfigRevision.IsZero() {
		return jobErr(seam.CodeJobInvalid, "foreground parent is incomplete")
	}
	if foreground.ExecutionTimeout < 0 {
		return jobErr(seam.CodeJobInvalid, "foreground execution timeout must be zero or positive")
	}
	// A zero deadline is no time limit, so nothing may claim to set one.
	if foreground.ExecutionDeadline.IsZero() && (foreground.ExecutionTimeout > 0 || !foreground.ParentDeadline.IsZero()) {
		return jobErr(seam.CodeJobInvalid, "foreground timeout or parent deadline has no execution deadline")
	}
	if !foreground.ParentDeadline.IsZero() && foreground.ExecutionDeadline.After(foreground.ParentDeadline) {
		return jobErr(seam.CodeJobInvalid, "foreground deadline exceeds accepted parent deadline")
	}
	return nil
}

func validForegroundSelection(p seam.JobParent) bool {
	if p.RouteModel == nil {
		return p.Binding.ModelBindingID != ""
	}
	return p.Binding == (seam.WorkBindingIntent{}) && p.RouteModel.RouteModelIntent.Complete()
}

func validateWaiterIdentity(target seam.JobWaiterIdentity) error {
	if err := validateTarget(target.JobTarget); err != nil {
		return err
	}
	if target.WaiterID == "" {
		return jobErr(seam.CodeJobInvalid, "foreground waiter identity is incomplete")
	}
	return nil
}

// waiterOf returns the job's waiter, optionally requiring waiterID.
func waiterOf(b body, waiterID seam.OpaqueID) (seam.JobWaiter, error) {
	if b.Waiter == nil || (waiterID != "" && b.Waiter.WaiterID != waiterID) {
		return seam.JobWaiter{}, jobErr(seam.CodeJobMissing, "foreground waiter was not found")
	}
	return *b.Waiter, nil
}

func (s *Store) ReadWaiter(_ context.Context, target seam.JobWaiterIdentity) (seam.JobWaiter, error) {
	if err := validateWaiterIdentity(target); err != nil {
		return seam.JobWaiter{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.loadRetained(target.JobTarget)
	if err != nil {
		return seam.JobWaiter{}, err
	}
	return waiterOf(b, target.WaiterID)
}

// ListWaiters returns the open waiters of one source operation that belong to
// principal. Open waiters belong to jobs that are still running, which this
// process knows. A job whose producer records a principal is listed only for
// that principal, the same rule TransferWaiter applies, so neither an attached
// nor a transferred waiter is exposed to another principal.
func (s *Store) ListWaiters(_ context.Context, principal, operation seam.OpaqueID) ([]seam.JobWaiter, error) {
	if operation == "" {
		return nil, jobErr(seam.CodeJobInvalid, "foreground waiter scope is incomplete")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	waiters := make([]seam.JobWaiter, 0)
	for target := range s.active {
		b, err := s.load(target)
		if err != nil {
			return nil, err
		}
		// Principal before waiter state: a job with a recorded producer
		// principal belongs to that principal alone, in every waiter state.
		if b.Record.Producer.PrincipalID != "" && b.Record.Producer.PrincipalID != principal {
			if w := b.Waiter; w != nil && w.Parent.OperationID == operation {
				s.log.Info("foreground waiter not listed: another principal", "receipt", true, "job_id", b.Record.JobID, "waiter_id", w.WaiterID,
					"producer_principal_id", b.Record.Producer.PrincipalID, "requested_principal_id", principal, "operation_id", operation,
					"effect", "the waiter is not exposed to this principal")
			}
			continue
		}
		w := b.Waiter
		if w == nil || w.Parent.OperationID != operation ||
			(w.State != seam.JobWaiterAttached && w.State != seam.JobWaiterTransferred) {
			continue
		}
		waiters = append(waiters, *w)
	}
	sort.Slice(waiters, func(i, j int) bool {
		if !waiters[i].CreatedAt.Equal(waiters[j].CreatedAt) {
			return waiters[i].CreatedAt.Before(waiters[j].CreatedAt)
		}
		return waiters[i].WaiterID < waiters[j].WaiterID
	})
	return waiters, nil
}
