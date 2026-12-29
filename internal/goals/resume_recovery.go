package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ResumeRecoveryCandidate returns the latest durable decision for this exact
// Resume, without the bounded GoalView history projection. The caller must
// distinguish a prepared wake, a claimed wake, and absent legacy evidence.
func (s *Store) ResumeRecoveryCandidate(ctx context.Context, principal seam.OpaqueID, receipt seam.GoalReceipt) (*seam.GoalContinuationDecision, error) {
	g, err := s.loadForUpdate(receipt.GoalID)
	if err != nil {
		return nil, err
	}
	d, err := resumeCandidate(g, principal, receipt)
	if err == nil && g.revision() != receipt.Revision && receipt.ReceiptID != g.body.StartupResumeReceipt {
		// A goal edit landed after the Resume was saved. Nothing else starts the goal (a check-in only wakes a
		// goal parked on children or the operator), so Resume still reconciles or binds a continuation, and a fresh
		// one is decided at the goal's current revision, not the Resume's.
		s.logEvent("goal resume recovery at current revision", append(resumeOrderAttrs(g, receipt, len(g.body.Decisions)-1), "receipt", true,
			"cause", "goal_changed_after_resume", "effect", "the continuation is reconciled or bound at the goal's current revision")...)
	}
	s.logResumeOrder(g, receipt, d, err)
	return d, err
}

func resumeCandidate(g *goal, principal seam.OpaqueID, receipt seam.GoalReceipt) (*seam.GoalContinuationDecision, error) {
	if receipt.Action != seam.GoalResume || receipt.GoalID != g.id() || g.body.PrincipalID != principal {
		return nil, fmt.Errorf("goals: resume recovery no longer owns the exact active goal revision")
	}
	found := false
	for _, r := range g.body.Receipts {
		if r.ReceiptID == receipt.ReceiptID && r.CommandID == receipt.CommandID && r.Action == seam.GoalResume && r.Revision == receipt.Revision {
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("goals: exact saved resume receipt is unavailable")
	}
	if g.body.State != seam.GoalActive {
		return nil, fmt.Errorf("%w: %s", ErrContinuationInactive, g.body.State)
	}
	if len(g.body.Decisions) == 0 {
		return nil, nil
	}
	d := g.body.Decisions[len(g.body.Decisions)-1]
	// Ordered by goal revision, never wall time (resume_order.go). A decision
	// made after this Resume was saved (a turn or child that ended, a check-in)
	// already owns the goal's next step: the Resume joins it, starting nothing
	// and blocking nothing.
	if decisionFollowsReceipt(d, receipt) {
		return nil, fmt.Errorf("a later decision owns the next step (decision %s, %s, at goal revision %d; Resume at revision %d): %w",
			d.DecisionID, d.Outcome, d.GoalRevision, receipt.Revision, ErrContinuationInactive)
	}
	if d.Admission != nil || d.Outcome == seam.GoalBoundaryJoinInbox {
		return &d, nil
	}
	if d.Outcome == seam.GoalBoundaryAwaitChildren || d.Outcome == seam.GoalBoundaryAwaitOperator || d.Outcome == seam.GoalBoundaryAwaitProvider || d.Outcome == seam.GoalBoundaryNotActive || d.Outcome == seam.GoalBoundaryCoverageUnavailable || d.Outcome == seam.GoalBoundaryInterruptedByHostShutdown {
		return nil, nil
	}
	if d.Outcome != seam.GoalBoundaryContinueReady || d.ContinuationCommand == "" {
		return nil, fmt.Errorf("goals: previous continuation evidence is incomplete")
	}
	return &d, nil
}

// RestoreResumeBinding rechecks the Resume and decision while holding the
// goal lock. Its caller owns the prepared wake lock and publishes only after
// this function restores the process-local index and any missing binding.
func (s *Store) RestoreResumeBinding(ctx context.Context, principal seam.OpaqueID, receipt seam.GoalReceipt, decisionID, itemID, commandID seam.OpaqueID) error {
	if decisionID == "" || itemID == "" || commandID == "" {
		return fmt.Errorf("goals: recovery requires exact decision, item and command")
	}
	defer s.lockGoal(receipt.GoalID, "restore_resume_binding")()
	g, err := s.loadForUpdate(receipt.GoalID)
	if err != nil {
		return err
	}
	d, err := resumeCandidate(g, principal, receipt)
	if err != nil {
		return err
	}
	if d == nil || d.DecisionID != decisionID || d.ContinuationCommand != commandID || d.Admission != nil {
		return fmt.Errorf("goals: saved continuation changed or was already admitted")
	}
	binding := seam.GoalContinuationInboxBinding{GoalID: g.id(), DecisionID: decisionID, InboxItemID: itemID}
	if d.InboxBinding != nil && *d.InboxBinding != binding {
		return fmt.Errorf("goals: saved inbox binding differs from prepared wake")
	}
	if existing, ok := s.ops.binding(itemID); ok && (existing.GoalID != g.id() || existing.DecisionID != decisionID) {
		return fmt.Errorf("goals: inbox item belongs to another continuation")
	}
	if d.InboxBinding == nil {
		g.body.Decisions[len(g.body.Decisions)-1].InboxBinding = &binding
		if err := s.save(g); err != nil {
			return err
		}
	}
	s.ops.putBinding(inboxBinding{GoalID: g.id(), DecisionID: decisionID, GoalRevision: d.GoalRevision, Command: commandID, InboxItemID: itemID, CreatedAt: time.Now().UTC()})
	s.logEvent("goal resume continuation rebound", "goal_id", g.id(), "resume_revision", receipt.Revision, "decision_id", decisionID, "command_id", commandID, "inbox_item_id", itemID)
	return nil
}
