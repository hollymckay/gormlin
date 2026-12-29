package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// AppendGoalAccountingSnapshot retains a completion-time view of what the goal
// cost. A snapshot of the same completion receipt and evidence already kept is
// returned as it is.
func (s *Store) AppendGoalAccountingSnapshot(ctx context.Context, snapshot seam.GoalAccountingSnapshot) (seam.GoalAccountingSnapshot, error) {
	if s == nil || s.homes == nil || snapshot.GoalID == "" || snapshot.CompletionReceiptID == "" || snapshot.EvidenceFingerprint == "" {
		return seam.GoalAccountingSnapshot{}, fmt.Errorf("goals: exact completion receipt and evidence fingerprint required")
	}
	if snapshot.State != "provisional" && snapshot.State != "settled" {
		return seam.GoalAccountingSnapshot{}, fmt.Errorf("goals: accounting snapshot state must be provisional or settled")
	}
	var result seam.GoalAccountingSnapshot
	err := s.mutate(snapshot.GoalID, func(g *goal) error {
		var receipt *seam.GoalReceipt
		for i := range g.body.Receipts {
			if g.body.Receipts[i].ReceiptID == snapshot.CompletionReceiptID {
				receipt = &g.body.Receipts[i]
			}
		}
		if receipt == nil {
			return fmt.Errorf("goals: goal %s has no receipt %s", snapshot.GoalID, snapshot.CompletionReceiptID)
		}
		if receipt.Action != seam.GoalComplete || receipt.Revision != snapshot.GoalRevision {
			return fmt.Errorf("goals: accounting snapshot does not match exact completion receipt")
		}
		for i := len(g.body.Accounting) - 1; i >= 0; i-- {
			old := g.body.Accounting[i]
			if old.CompletionReceiptID != snapshot.CompletionReceiptID {
				continue
			}
			old, err := s.snapshotAt(g, i)
			if err != nil {
				return err
			}
			if old.EvidenceFingerprint == snapshot.EvidenceFingerprint || old.State == "settled" && snapshot.State == "provisional" && !addsMembership(snapshot, old) {
				result = old
				return errNothingToSave
			}
			break
		}
		if snapshot.SnapshotID == "" {
			snapshot.SnapshotID = seam.NewOpaqueID()
		}
		if snapshot.CreatedAt.IsZero() {
			snapshot.CreatedAt = time.Now().UTC()
		}
		a := &snapshot.Accounting
		if a.Attempts == nil {
			a.Attempts = []seam.GoalAttemptAccounting{}
		}
		if a.RoleTotals == nil {
			a.RoleTotals = []seam.GoalRoleAccounting{}
		}
		if a.Breakdowns == nil {
			a.Breakdowns = []seam.GoalIdentityAccounting{}
		}
		if a.Spend == nil {
			a.Spend = []seam.GoalSpendAccounting{}
		}
		if a.UnallocatedAttemptIDs == nil {
			a.UnallocatedAttemptIDs = []seam.OpaqueID{}
		}
		g.body.Accounting = append(g.body.Accounting, snapshot)
		result = snapshot
		return nil
	})
	if err != nil && err != errNothingToSave {
		return seam.GoalAccountingSnapshot{}, err
	}
	return result, nil
}

func (s *Store) CompletionReceipt(ctx context.Context, principal, goalID, receipt seam.OpaqueID) (seam.GoalReceipt, error) {
	if s == nil || s.homes == nil || goalID == "" || receipt == "" {
		return seam.GoalReceipt{}, fmt.Errorf("goals: goal and completion receipt required")
	}
	job, err := s.readJob(goalID)
	if err != nil {
		return seam.GoalReceipt{}, err
	}
	g, err := s.selected(ctx, job, "receipts")
	if err != nil {
		return seam.GoalReceipt{}, err
	}
	for _, r := range g.body.Receipts {
		if r.ReceiptID == receipt {
			if r.Action != seam.GoalComplete {
				return seam.GoalReceipt{}, fmt.Errorf("goals: exact receipt is not a completion receipt")
			}
			return r, nil
		}
	}
	return seam.GoalReceipt{}, fmt.Errorf("goals: goal %s has no receipt %s", goalID, receipt)
}

// A late computation may predate newer memberships on the goal. Compare
// the two snapshots themselves, not the membership list at write time.
func addsMembership(next, old seam.GoalAccountingSnapshot) bool {
	seen := make(map[seam.GoalUsageMembership]bool, len(old.Accounting.Attempts))
	for _, a := range old.Accounting.Attempts {
		seen[a.Membership] = true
	}
	for _, a := range next.Accounting.Attempts {
		if !seen[a.Membership] {
			return true
		}
	}
	return false
}
