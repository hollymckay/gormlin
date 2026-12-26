package jobs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *controlRig) race(t *testing.T, round int, pair [2]string) string {
	admission := r.admit(t, round)
	answers := r.sendPair(admission, round, pair)
	for _, a := range answers {
		if a.err != nil {
			return fmt.Sprintf("%s answered with an error: %s\n%s", a.kind, describeErr(a.err), r.warnings(admission.Job.JobID))
		}
	}
	job, err := r.store.Get(context.Background(), admission.Job.JobTarget)
	if err != nil {
		t.Fatal(err)
	}
	waiter, err := r.store.ReadWaiter(context.Background(), admission.Waiter.JobWaiterIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if problem := judgeControls(answers, job, waiter); problem != "" {
		return problem
	}
	if round < 2 && !decided(answers[round]) {
		return fmt.Sprintf("%s was sent first, alone, and did not decide", answers[round].kind)
	}
	// The second control's INFO receipt names the first; nothing is a warning.
	for i, a := range answers {
		winner := answers[1-i].kind
		msg := map[string]string{ctlMove: "foreground move refused", ctlDeadline: "foreground fence not applied",
			ctlTurnStop: "foreground fence not applied", ctlCancel: "job cancel found an earlier decision"}[a.kind]
		if (!decided(a) || (a.kind == ctlCancel && decided(answers[1-i]))) && !r.hasReceipt(admission.Job.JobID, msg, receiptFor(winner)) {
			return fmt.Sprintf("%s has no receipt %q naming %s first", a.kind, msg, receiptFor(winner))
		}
	}
	if warned := r.warnings(admission.Job.JobID); warned != "" {
		return "a control that lost a race was logged as a warning:\n" + warned
	}
	// Asked again, each control gives the same answer and changes nothing.
	for _, a := range answers {
		again := r.send(admission, a.kind, a.label)
		if again.err != nil || decided(again) != decided(a) {
			return fmt.Sprintf("%s asked again: decided %v, was %v, error %s", a.kind, decided(again), decided(a), describeErr(again.err))
		}
	}
	return ""
}

// judgeControls checks the answers against the job and waiter as written.
func judgeControls(answers [2]controlAnswer, job seam.JobRecord, waiter seam.JobWaiter) string {
	a, b := answers[0], answers[1]
	if a.kind == ctlCancel || b.kind == ctlCancel {
		other := a
		if a.kind == ctlCancel {
			other = b
		}
		if !job.CancelRequested {
			return "a cancel was admitted but the job is not stopping"
		}
		if decided(other) {
			return writtenAs(other, ctlCancel, job, waiter)
		}
		if !names(refusedFor(other), ctlCancel) {
			return fmt.Sprintf("%s was refused naming %q, but the cancel decided", other.kind, refusedFor(other))
		}
		if waiter.State != seam.JobWaiterAttached || waiter.FenceReason != "" {
			return fmt.Sprintf("the cancel decided but the waiter reads %s, fence %q", waiter.State, waiter.FenceReason)
		}
		return ""
	}
	switch {
	case decided(a) && decided(b):
		return fmt.Sprintf("both %s and %s decided", a.kind, b.kind)
	case !decided(a) && !decided(b):
		return fmt.Sprintf("neither %s (%q) nor %s (%q) decided", a.kind, refusedFor(a), b.kind, refusedFor(b))
	}
	won, lost := a, b
	if decided(b) {
		won, lost = b, a
	}
	if !names(refusedFor(lost), won.kind) {
		return fmt.Sprintf("%s was refused naming %q, but %s decided", lost.kind, refusedFor(lost), won.kind)
	}
	return writtenAs(won, lost.kind, job, waiter)
}

// writtenAs checks that the job file shows the winner's decision and no other.
func writtenAs(won controlAnswer, other string, job seam.JobRecord, waiter seam.JobWaiter) string {
	switch won.kind {
	case ctlMove:
		if waiter.State != seam.JobWaiterTransferred || waiter.TransferCommandID != seam.OpaqueID("move-"+won.label) || waiter.FenceReason != "" {
			return fmt.Sprintf("the move %s decided but the waiter reads %s by %q, fence %q", won.label, waiter.State, waiter.TransferCommandID, waiter.FenceReason)
		}
		if other != ctlCancel && job.CancelRequested {
			return "the move decided but the job is also being stopped"
		}
	case ctlDeadline, ctlTurnStop:
		reason := seam.JobFenceExecutionDeadline
		if won.kind == ctlTurnStop {
			reason = seam.JobFenceParentCancelled
		}
		if waiter.State != seam.JobWaiterAttached || waiter.FenceReason != reason || waiter.TransferCommandID != "" || !job.CancelRequested {
			return fmt.Sprintf("the %s decided but the waiter reads %s, fence %q, moved by %q, stopping %v", won.kind, waiter.State, waiter.FenceReason, waiter.TransferCommandID, job.CancelRequested)
		}
	}
	return ""
}
