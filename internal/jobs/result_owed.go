package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Manual archive classifies a foreground result this way; delete does not ask (gormlin:189).
type disposition int

const (
	// owesNothing: no waiter ever existed, or the foreground caller was still attached when the job ended and
	// received the result in line (settleWaiter returns no delivery for a waiter that was never transferred).
	owesNothing disposition = iota
	// transferred: the waiter was handed to the parent, so the result travels as a delivery recorded in this file.
	transferred
	// unsettled: the file cannot be shown to owe nothing (a waiter that has not ended, a delivery with no
	// transferred waiter, a transfer with no delivery yet).
	unsettled
)

func resultDisposition(b body) (disposition, string) {
	w := b.Waiter
	switch {
	case w == nil && b.Delivery == nil:
		return owesNothing, ""
	case w == nil:
		return unsettled, "a result delivery exists without its foreground waiter"
	case w.TransferCommandID == "" && b.Delivery != nil:
		return unsettled, "a result delivery exists for a waiter that was never transferred"
	case w.TransferCommandID == "" && b.Record.State == seam.JobTerminal:
		return owesNothing, ""
	case w.TransferCommandID == "":
		return unsettled, "its waiter is " + string(w.State)
	case b.Delivery == nil:
		return unsettled, "transferred to its parent and no delivery is recorded yet"
	}
	return transferred, ""
}

// ResultOwed says whether a finished command job still owes its result to a parent conversation, and why
// (gormlin_bugs:196). The job file is the evidence, not the in-process queue: the delivery is written into
// the same file write that ends the waiter, so a queue that is full, late or capped cannot hide it.
//
// A delivery that is pending or held is owed. One recorded as enrolled by this run of the app is delivered.
// One recorded as enrolled by an earlier run is delivered only when the parent's transcript holds its item:
// that is the proof the recovery pass asks for too (outbox_rebuild.go), and until it is shown the result is
// owed. An error means the evidence could not be read; the caller leaves the job alone.
func (s *Store) ResultOwed(ctx context.Context, job jobfiles.Job) (owed bool, why string, err error) {
	b, err := decodeBody(job, seam.JobTarget{})
	if err != nil {
		return false, "", fmt.Errorf("read command job %s: %w", job.ID, err)
	}
	if err := validateResultIdentity(b); err != nil {
		return false, "", err
	}
	switch disp, reason := resultDisposition(b); disp {
	case owesNothing:
		return false, "", nil
	case unsettled:
		return true, reason, nil
	}
	if err := validateTransferredResult(b); err != nil {
		return false, "", err
	}
	d := b.Delivery
	if d.Resolution != nil && d.Resolution.State == seam.JobResultResolutionSettled &&
		(d.State == seam.JobResultDelivered || d.State == seam.JobResultDismissed) {
		return false, "", nil
	}
	if d.State != seam.JobResultEnrolled {
		return true, "result delivery is " + string(d.State), nil
	}
	if b.DeliveryEpoch == s.deliveryEpoch {
		return false, "", nil
	}
	s.observerMu.RLock()
	committed := s.committed
	s.observerMu.RUnlock()
	if committed == nil {
		return true, "its wake was enrolled by an earlier run and the parent transcript cannot be checked yet", nil
	}
	parent := b.Waiter.Parent.Conversation.ConversationID
	done, err := committed(ctx, parent, JobResultSourceRef(b.Record.JobID), resultCommittedSince(b))
	switch {
	case err != nil:
		return false, "", fmt.Errorf("check the parent transcript of command job %s: %w", job.ID, err)
	case !done:
		return true, "its wake was enrolled by an earlier run and the parent transcript holds no committed item", nil
	}
	return false, "", nil
}

var ErrResultOwed = errors.New("this job's result hasn't reached its conversation yet")

// RefuseArchive protects results still owed to a parent while placement holds the owner fence.
func (s *Store) RefuseArchive(job jobfiles.Job) error {
	owed, reason, err := s.ResultOwed(context.Background(), job)
	if err != nil {
		s.log.Warn("command job archive refused", "job_id", job.ID, "code", "result_evidence_unreadable", "cause", err.Error())
		return err
	}
	if owed {
		s.log.Info("command job archive refused", "job_id", job.ID, "code", "result_owed", "cause", reason)
		return ErrResultOwed
	}
	return nil
}
