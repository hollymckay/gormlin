package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) RecordGoalContinuationAdmission(ctx context.Context, admission seam.GoalContinuationAdmission) error {
	if admission.GoalID == "" || admission.DecisionID == "" || admission.InboxItemID == "" || admission.OperationID == "" || admission.ReceiptID == "" {
		return fmt.Errorf("goals: continuation admission needs exact inbox, operation, and receipt references")
	}
	defer s.lockGoal(admission.GoalID, "record_continuation_admission")()
	g, err := s.loadForUpdate(admission.GoalID)
	if err != nil {
		return err
	}
	idx := -1
	for i := range g.body.Decisions {
		if g.body.Decisions[i].DecisionID == admission.DecisionID {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("goals: goal %s has no continuation decision %s", admission.GoalID, admission.DecisionID)
	}
	d := g.body.Decisions[idx]
	if d.ContinuationCommand == "" && d.Outcome != seam.GoalBoundaryJoinInbox {
		return fmt.Errorf("goals: this decision did not authorize a continuation")
	}
	if d.Outcome == seam.GoalBoundaryJoinInbox {
		found := false
		for _, id := range d.ExistingInboxItems {
			found = found || id == admission.InboxItemID
		}
		if !found {
			return fmt.Errorf("goals: join admission does not reference an observed inbox item")
		}
	} else {
		bound, ok := s.ops.bindingForDecision(admission.DecisionID)
		if !ok {
			return fmt.Errorf("goals: decision %s has no inbox binding to admit", admission.DecisionID)
		}
		if bound != admission.InboxItemID {
			return fmt.Errorf("goals: accepted inbox item differs from the pre-dispatch binding")
		}
	}
	snapshot, hasSnapshot := s.ops.snapshot(admission.OperationID)
	if hasSnapshot {
		if snapshot.GoalID != admission.GoalID || snapshot.GoalRevision != admission.GoalRevision {
			return fmt.Errorf("goals: accepted operation snapshot attribution does not match admission")
		}
	} else {
		if d.Outcome != seam.GoalBoundaryJoinInbox && d.Outcome != seam.GoalBoundaryContinueReady {
			return fmt.Errorf("goals: accepted operation has no matching goal snapshot or eligible inbox join")
		}
		if admission.GoalRevision != 0 {
			var valid bool
			if d.Outcome == seam.GoalBoundaryContinueReady {
				valid = s.validMultiGoalJoinAdmission(g, d, admission)
			} else {
				valid = s.validJoinedOperationAdmission(g, d, admission)
			}
			if !valid {
				return fmt.Errorf("goals: joined operation has no matching snapshot, command receipt, or explicit multi-goal selection")
			}
		}
	}
	if d.Admission != nil {
		if *d.Admission == admission {
			return nil
		}
		return fmt.Errorf("goals: continuation decision already has a different admission")
	}
	if !hasSnapshot && g.body.State != seam.GoalActive {
		s.logEvent("goal control admission superseded before capture", "goal_id", admission.GoalID,
			"goal_revision", admission.GoalRevision, "decision_id", admission.DecisionID,
			"operation_id", admission.OperationID, "state", g.body.State)
		return nil
	}
	g.body.Decisions[idx].Admission = &admission
	return s.save(g)
}

// AttributeUsageAttempt must leave a durable fact before provider handoff.
// Release the cross-goal decision lock before flushing the exact goal.
func (s *Store) AttributeUsageAttempt(ctx context.Context, goalID seam.OpaqueID, revision uint64, attempt seam.OpaqueID, role string) error {
	if err := s.stageUsageAttempt(ctx, goalID, revision, attempt, role); err != nil {
		return err
	}
	return s.flushGoalAttribution(goalID, "before_dispatch")
}

func (s *Store) stageUsageAttempt(ctx context.Context, goalID seam.OpaqueID, revision uint64, attempt seam.OpaqueID, role string) error {
	if goalID == "" || attempt == "" || (role != "primary" && role != "delegated") {
		return fmt.Errorf("goals: exact goal, attempt, and supported work role required")
	}
	// Which goal an attempt belongs to is decided across every goal (link lock); the index answers it.
	s.cross.link.Lock()
	defer s.cross.link.Unlock()
	// The provider boundary just admitted a fresh attempt (message/policy_admission.go).
	// Historical repairs check exact reverse links before taking this lock.
	if err := s.indexOne(ctx, goalID); err != nil {
		return err
	}
	conflict := false
	if owner, held := s.attemptOwnerOf(attempt); held {
		if owner.goal == goalID && owner.revision == revision && owner.role == role {
			return nil
		}
		conflict = true
		if owner.goal != goalID {
			// The holder may have been deleted since the index saw it; only then is there no conflict.
			if s.deleted(owner.goal) {
				s.dropDeleted(owner.goal)
				conflict = false
			}
		}
	}
	// Staging waits for no file write: this holds the link lock every goal's requests need.
	if !conflict && s.revisionConfirmed(goalID, revision) {
		s.stageMembership(goalID, membershipRecord{AttemptID: attempt, GoalRevision: revision, WorkRole: role, LinkedAt: time.Now().UTC()})
		return nil
	}
	defer s.lockGoal(goalID, "attribute_usage_attempt")()
	target, err := s.loadForUpdate(goalID)
	if err != nil {
		return err
	}
	if _, ok := target.specAt(revision); !ok {
		return fmt.Errorf("goals: goal %s has no revision %d", goalID, revision)
	}
	if conflict {
		target.body.Unallocated = append(target.body.Unallocated, unallocatedRecord{AttemptID: attempt,
			Reason: "attempt already has another explicit goal attribution", ObservedAt: time.Now().UTC()})
		if err = s.save(target); err != nil {
			return err
		}
		return fmt.Errorf("goals: usage attempt already has a different explicit goal attribution; it remains unallocated here")
	}
	s.confirmRevision(goalID, revision)
	s.stageMembership(goalID, membershipRecord{AttemptID: attempt, GoalRevision: revision, WorkRole: role, LinkedAt: time.Now().UTC()})
	return nil
}

// RecordGoalChildOriginOutcome records exact terminal child evidence.
func (s *Store) RecordGoalChildOriginOutcome(ctx context.Context, goalID, origin seam.OpaqueID, state string, observed time.Time) error {
	if goalID == "" || origin == "" || (state != "completed" && state != "failed" && state != "canceled" && state != "interrupted" && state != "settled") {
		return fmt.Errorf("goals: exact child origin and observed terminal state required")
	}
	if observed.IsZero() {
		observed = time.Now().UTC()
	}
	return s.mutate(goalID, func(g *goal) error {
		for i := range g.body.Children {
			c := &g.body.Children[i]
			if c.WorkOriginID != origin {
				continue
			}
			if c.State == "outstanding" {
				c.State, c.ObservedAt = state, observed.UTC()
				return nil
			}
			if c.State != state {
				return fmt.Errorf("goals: child origin already has a different terminal observation")
			}
			return nil
		}
		return fmt.Errorf("goals: goal %s has no child origin %s", goalID, origin)
	})
}

func (s *Store) RecordGoalCancellation(ctx context.Context, observation seam.GoalCancellationObservation) error {
	if observation.GoalID == "" || observation.OperationID == "" || observation.State == "" {
		return fmt.Errorf("goals: exact goal, operation, and observed cancellation state required")
	}
	if observation.ObservedAt.IsZero() {
		observation.ObservedAt = time.Now().UTC()
	}
	// The store, not the caller, says which process recorded it (boot_epoch.go).
	observation.BootEpoch = s.epoch
	return s.mutate(observation.GoalID, func(g *goal) error {
		for i := range g.body.Cancellations {
			old := &g.body.Cancellations[i]
			if old.OperationID != observation.OperationID {
				continue
			}
			if old.State == observation.State && old.Cause == observation.Cause {
				return nil
			}
			if old.State != "dispatch_pending" && old.State != "requested" {
				return fmt.Errorf("goals: cancellation observation already has a terminal result")
			}
			*old = observation
			settleReceiptCancellations(g)
			return nil
		}
		g.body.Cancellations = append(g.body.Cancellations, observation)
		settleReceiptCancellations(g)
		return nil
	})
}

var _ seam.GoalContinuationAuthority = (*Store)(nil)
var _ seam.GoalUsageMembershipWriter = (*Store)(nil)
var _ seam.GoalCancellationObserver = (*Store)(nil)
