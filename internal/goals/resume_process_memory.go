package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ContinuationHeldInProcess reports whether THIS process still holds the
// operation the decision's continuation was admitted to, and any inbox item
// that continuation was bound to. Operations and inbox items end with the
// process (opmem.go), so an operation or item the saved decision names but this
// process does not hold died with the previous one: no terminal boundary will
// ever decide it, and Resume must bind a fresh continuation instead of waiting
// on it.
func (s *Store) ContinuationHeldInProcess(d seam.GoalContinuationDecision) (operation, inboxItem bool) {
	if d.Admission != nil {
		_, operation = s.ops.snapshot(d.Admission.OperationID)
		if _, held := s.ops.binding(d.Admission.InboxItemID); held {
			inboxItem = true
		}
	}
	if d.InboxBinding != nil {
		if _, held := s.ops.binding(d.InboxBinding.InboxItemID); held {
			inboxItem = true
		}
	}
	for _, item := range d.ExistingInboxItems {
		if _, held := s.ops.binding(item); held {
			inboxItem = true
		}
	}
	return operation, inboxItem
}

// ResumeBoundaryDecision returns the decision the exact Resume command's
// boundary recorded, or nil when that command recorded none (the goal changed
// first, or the saved wake was restored instead). It reads and writes nothing
// else, so an outcome can be reported without evaluating the boundary again.
func (s *Store) ResumeBoundaryDecision(ctx context.Context, goalID, commandID seam.OpaqueID) (*seam.GoalContinuationDecision, error) {
	g, err := s.loadForUpdate(goalID)
	if err != nil {
		return nil, err
	}
	for i := len(g.body.Decisions) - 1; i >= 0; i-- {
		if d := g.body.Decisions[i]; d.BoundaryCommandID == commandID && d.BoundaryOperationID == "" {
			g.normalizeDecision(&d)
			return &d, nil
		}
	}
	return nil, nil
}

// DecisionAfterResume returns the goal's latest decision when it was recorded
// after the exact Resume receipt (ordered by goal revision, resume_order.go):
// a turn or child that ended between the Resume's reconcile and its own
// boundary decided first, and that decision owns the next step. When none
// follows the Resume it returns nil and says what the goal shows instead.
func (s *Store) DecisionAfterResume(ctx context.Context, receipt seam.GoalReceipt) (*seam.GoalContinuationDecision, string, error) {
	g, err := s.loadForUpdate(receipt.GoalID)
	if err != nil {
		return nil, "", err
	}
	n := len(g.body.Decisions)
	if n > 0 && decisionFollowsReceipt(g.body.Decisions[n-1], receipt) {
		d := g.body.Decisions[n-1]
		g.normalizeDecision(&d)
		return &d, "", nil
	}
	cause := "the goal has no continuation decision"
	if n > 0 {
		last := g.body.Decisions[n-1]
		cause = fmt.Sprintf("the goal's latest decision %s (%s, goal revision %d) precedes this Resume (revision %d)", last.DecisionID, last.Outcome, last.GoalRevision, receipt.Revision)
	}
	if s.goalStopping(receipt.GoalID) {
		cause = "a Stop of this goal is in flight; " + cause
	}
	return nil, cause, nil
}

// GoalStopInFlight is the process-local Stop fence, which is raised before the
// Stop can write its durable receipt.
func (s *Store) GoalStopInFlight(goalID seam.OpaqueID) bool { return s.goalStopping(goalID) }

// ResumeLifecycleChange returns the newest lifecycle command after this exact
// Resume. Unrelated progress and edits are not evidence that admission lost
// a lifecycle race.
func (s *Store) ResumeLifecycleChange(receipt seam.GoalReceipt) (*seam.GoalReceipt, error) {
	g, err := s.loadForUpdate(receipt.GoalID)
	if err != nil {
		return nil, err
	}
	for i := len(g.body.Receipts) - 1; i >= 0; i-- {
		later := g.body.Receipts[i]
		if later.Revision <= receipt.Revision {
			break
		}
		switch later.Action {
		case seam.GoalPause, seam.GoalResume, seam.GoalStop, seam.GoalComplete:
			return &later, nil
		}
	}
	return nil, nil
}
