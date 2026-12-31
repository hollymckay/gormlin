package goals

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) RecordGoalUsageAttributionRepair(ctx context.Context, repair seam.GoalUsageAttributionRepair) (bool, error) {
	changes, err := s.RecordGoalUsageAttributionRepairs(ctx, []seam.GoalUsageAttributionRepair{repair})
	return changes[0], err
}

// validateAttributionRepair checks the identity a repair must carry and stamps
// the time it was observed when the caller did not.
func validateAttributionRepair(repair *seam.GoalUsageAttributionRepair) error {
	c := repair.Candidate
	if c.GoalID == "" || c.WorkOriginID == "" || repair.Disposition == "" || repair.Disposition == "attributed" && c.ParentOperationID == "" {
		return fmt.Errorf("goals: exact child attribution repair identity required")
	}
	if repair.ObservedAt.IsZero() {
		repair.ObservedAt = time.Now().UTC()
	}
	if repair.Disposition == "attributed" && (repair.AttemptID == "" || !c.ParentSnapshotValid || repair.Source.OriginKind != "child" || repair.Source.OperationID == "") {
		return fmt.Errorf("goals: attribution repair lacks complete canonical evidence")
	}
	return nil
}

// applyAttributionRepair changes g in memory only; the caller saves. It
// returns the repair as recorded (a conflict rewrites its disposition) and
// whether it was new: a repair kept in the goal's repair list for the first time, or an attributed attempt that
// gained its membership (an attributed attempt is not kept as a repair).
func (s *Store) applyAttributionRepair(g *goal, repair seam.GoalUsageAttributionRepair) (recorded seam.GoalUsageAttributionRepair, productive, fresh bool, err error) {
	c := repair.Candidate
	var link *childRecord
	for i := range g.body.Children {
		if g.body.Children[i].WorkOriginID == c.WorkOriginID {
			link = &g.body.Children[i]
		}
	}
	if link == nil || link.GoalRevision != c.GoalRevision || link.ParentOperationID != c.ParentOperationID {
		return repair, false, false, fmt.Errorf("goals: child attribution candidate changed from its recorded link")
	}
	if g.body.PrincipalID != c.PrincipalID || g.body.StandingAgentID != c.StandingAgentID {
		return repair, false, false, fmt.Errorf("goals: child attribution candidate scope changed")
	}
	productive = false
	if repair.Disposition == "source_verified" {
		if !c.ParentSnapshotValid || g.body.PrincipalID != c.PrincipalID || repair.Source.PrincipalID != c.PrincipalID ||
			repair.Source.WorkOriginID != c.WorkOriginID || repair.Source.ParentOperationID != c.ParentOperationID || repair.Source.OperationID == "" ||
			repair.Source.OriginKind != "child" || repair.Source.ConversationID == "" || repair.Source.Target.ConversationID != repair.Source.ConversationID ||
			repair.Source.Target.StandingAgentID == "" || repair.Source.ProducerStandingAgentID == "" {
			return repair, false, false, fmt.Errorf("goals: verified source does not match exact child attribution")
		}
		productive = qualifyPriorAttribution(g, repair)
	}
	// Absence (including archive retention) cannot disprove a saved link.
	if repair.Disposition == "incomplete" {
		return repair, false, false, nil
	}
	if repair.Disposition == "attributed" {
		conflict, changed, repairErr := s.repairGoalUsageMembership(g, repair)
		if repairErr != nil {
			return repair, false, false, repairErr
		}
		productive = changed
		if conflict {
			repair.Disposition = "conflict"
			repair.Cause = "existing goal snapshot or attempt membership names a different attribution"
		}
	}
	if repair.Disposition == "conflict" && repair.AttemptID != "" {
		known := false
		for _, u := range g.body.Unallocated {
			known = known || u.AttemptID == repair.AttemptID
		}
		if !known {
			productive = true
			g.body.Unallocated = append(g.body.Unallocated, unallocatedRecord{AttemptID: repair.AttemptID, Reason: repair.Cause, ObservedAt: repair.ObservedAt.UTC()})
		}
	}
	if repair.Disposition == "attributed" {
		// The membership is the record of an attributed attempt; it carries its origin and source operation
		// (repairGoalUsageMembership), so no ~1 KB copy of the candidate, source and target is kept per attempt.
		return repair, productive, productive, nil
	}
	fresh = !hasRepairObservation(g, repair)
	if fresh {
		g.body.Repairs = append(g.body.Repairs, repair)
	}
	return repair, productive, fresh, nil
}

func hasRepairObservation(g *goal, repair seam.GoalUsageAttributionRepair) bool {
	repair.ObservedAt = time.Time{}
	for _, old := range g.body.Repairs {
		old.ObservedAt = time.Time{}
		if old == repair {
			return true
		}
	}
	return false
}

// repairGoalUsageMembership attributes a child's usage attempt to the goal of
// its parent. It reports a conflict when something else already claims either
// the operation or the attempt, and whether it changed the goal.
func (s *Store) repairGoalUsageMembership(g *goal, repair seam.GoalUsageAttributionRepair) (conflict, changed bool, err error) {
	c, source := repair.Candidate, repair.Source
	if source.PrincipalID != g.body.PrincipalID || source.WorkOriginID != c.WorkOriginID || source.ParentOperationID != c.ParentOperationID ||
		source.ProducerStandingAgentID == "" || source.ConversationID == "" || source.Target.ConversationID != source.ConversationID || source.Target.StandingAgentID == "" ||
		source.OriginKind != "child" {
		return false, false, fmt.Errorf("goals: canonical child source differs from goal link and parent snapshot")
	}
	var link childRecord
	for _, l := range g.body.Children {
		if l.WorkOriginID == c.WorkOriginID {
			link = l
		}
	}
	parent, _, found, err := s.parentSnapshotOf(g, link)
	if err != nil {
		return false, false, err
	}
	if !found || parent.GoalID != c.GoalID || parent.GoalRevision != c.GoalRevision || parent.PrincipalID != c.PrincipalID || parent.StandingAgentID != c.StandingAgentID {
		return false, false, fmt.Errorf("goals: the parent operation's goal snapshot is unavailable for child attribution")
	}
	if repair.AttemptID == "" {
		return false, false, fmt.Errorf("goals: exact canonical attempt required")
	}
	// The child's snapshot as held in memory: only its goal, revision, scope, role and lineage are compared, so the
	// goal file is not read again for its activation receipt (snapshotFor) under this goal's lock.
	child, childFound := s.ops.snapshot(source.OperationID)
	if childFound && (child.GoalID != c.GoalID || child.GoalRevision != c.GoalRevision || child.StandingAgentID != c.StandingAgentID ||
		child.WorkRole != "delegated" || child.ParentOperationID != c.ParentOperationID || child.WorkOriginID != c.WorkOriginID) {
		return true, false, nil
	}
	if sel, selected := s.ops.selection(source.OperationID); selected && sel.Reason != "no_active_goal" {
		return true, false, nil
	}
	if owner, held := s.attemptOwnerOf(repair.AttemptID); held && (owner.goal != c.GoalID || owner.revision != c.GoalRevision || owner.role != "delegated") {
		return true, false, nil
	}
	if !childFound {
		s.ops.putSnapshot(seam.GoalExecutionSnapshot{OperationID: source.OperationID, GoalID: c.GoalID, GoalRevision: c.GoalRevision,
			PrincipalID: c.PrincipalID, StandingAgentID: c.StandingAgentID, ConversationID: source.ConversationID, WorkRole: "delegated",
			ParentOperationID: c.ParentOperationID, WorkOriginID: c.WorkOriginID, Spec: parent.Spec, CapturedAt: repair.ObservedAt.UTC()})
		changed = true
	}
	for i, m := range g.body.Memberships {
		if m.AttemptID == repair.AttemptID {
			if m.OriginID != "" && m.OriginID != c.WorkOriginID {
				return true, false, nil
			}
			if m.OriginID == "" {
				// A live admission already linked this attempt. Record the verified origin
				// at its existing position so the next boot can prove child attribution.
				if !g.ownsMemberships {
					g.body.Memberships = slices.Clone(g.body.Memberships)
					g.ownsMemberships = true
				}
				m.OriginID = c.WorkOriginID
				m.SourceOperationID = source.OperationID
				g.body.Memberships[i] = m
				return false, true, nil
			}
			return false, changed, nil
		}
	}
	rec := membershipRecord{AttemptID: repair.AttemptID, GoalRevision: c.GoalRevision, WorkRole: "delegated", LinkedAt: repair.ObservedAt.UTC(),
		OriginID: c.WorkOriginID, SourceOperationID: source.OperationID}
	g.body.Memberships = append(g.body.Memberships, rec)
	// Staged as well as appended: the caller's save settles it, and a failed save leaves it to the flush timer.
	s.stageMembership(g.id(), rec)
	return false, true, nil
}
