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
		if g.body.State == seam.GoalPaused {
			return fmt.Errorf("goals: accounting deferred while goal %s is paused", snapshot.GoalID)
		}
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
		// The calculation runs outside lockGoal. Compare its inputs with the
		// locked goal, including corrections that kept the membership itself.
		current := g.accountingInputsMatch(snapshot)
		for i := len(g.body.Accounting) - 1; i >= 0; i-- {
			old := g.body.Accounting[i]
			if old.CompletionReceiptID != snapshot.CompletionReceiptID {
				continue
			}
			old, err := s.snapshotAt(g, i)
			if err != nil {
				return err
			}
			if !current || old.EvidenceFingerprint == snapshot.EvidenceFingerprint || losesUsage(old.Accounting, snapshot.Accounting) || snapshot.State == "provisional" && g.settled(*receipt) {
				result = old
				return errNothingToSave
			}
			break
		}
		// A first provisional record may have no usage reader. It remains
		// queued. A settled record must cover every request at this revision.
		if snapshot.State == "settled" && !current {
			return fmt.Errorf("goals: completion inputs changed before settlement of %s", receipt.ReceiptID)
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

func (g *goal) accountingInputsMatch(snapshot seam.GoalAccountingSnapshot) bool {
	ids := snapshot.Accounting.UnallocatedAttemptIDs
	if len(ids) != len(g.body.Unallocated) || snapshot.State == "settled" && len(ids) != 0 {
		return false
	}
	for i, u := range g.body.Unallocated {
		if ids[i] != u.AttemptID {
			return false
		}
	}
	return membershipsCovered(g.body.Memberships, snapshot.GoalRevision, snapshot.Accounting.Attempts)
}

// A missing canonical row, or an older concurrent observation, is not
// evidence that a request disappeared. Never replace positive evidence with it.
func losesUsage(saved, next seam.GoalAccountingView) bool {
	rows := make(map[seam.OpaqueID]*seam.GoalAttemptAccounting, len(next.Attempts))
	for i := range next.Attempts {
		a := &next.Attempts[i]
		rows[a.Membership.AttemptID] = a
	}
	for _, a := range saved.Attempts {
		if a.Outcome == "unavailable" {
			continue
		}
		b, ok := rows[a.Membership.AttemptID]
		if !ok || LosesAttemptEvidence(&a, b) {
			return true
		}
	}
	return false
}

// LosesAttemptEvidence is checked both while merging an exact read and against
// the latest snapshot under the write lock. An unpriced observation cannot
// replace an immutable estimate, even if another request advanced.
func LosesAttemptEvidence(a, b *seam.GoalAttemptAccounting) bool {
	if b.Membership != a.Membership || b.Outcome == "unavailable" || b.EvidenceCount < a.EvidenceCount ||
		a.FinishedAt != nil && b.FinishedAt == nil || a.NoEffectQualified && !b.NoEffectQualified ||
		a.Coverage == "complete" && b.Coverage != "complete" && !b.NoEffectQualified ||
		a.LastObservedAt != nil && (b.LastObservedAt == nil || a.LastObservedAt.After(*b.LastObservedAt)) {
		return true
	}
	// A later observation can correct a count, but absence isn't a correction.
	x, y := a.Counters, b.Counters
	if x.TotalTokens != nil && y.TotalTokens == nil || x.InputTokens != nil && y.InputTokens == nil ||
		x.OutputTokens != nil && y.OutputTokens == nil || x.ReasoningTokens != nil && y.ReasoningTokens == nil ||
		x.CacheReadTokens != nil && y.CacheReadTokens == nil || x.CacheWriteTokens != nil && y.CacheWriteTokens == nil ||
		x.CacheWrite5mTokens != nil && y.CacheWrite5mTokens == nil || x.CacheWrite1hTokens != nil && y.CacheWrite1hTokens == nil {
		return true
	}
	for _, prior := range a.Valuations {
		old := prior.Estimate
		if old == nil || old.Currency == nil || old.Amount == nil && old.ValuedSubtotal == nil {
			continue
		}
		covered := false
		for _, value := range b.Valuations {
			next := value.Estimate
			if value.Kind == prior.Kind && next != nil && next.Currency != nil && *next.Currency == *old.Currency &&
				(next.Amount != nil || next.ValuedSubtotal != nil) && (old.Amount == nil || next.Amount != nil) &&
				(old.Coverage != "complete" || next.Coverage == "complete") {
				covered = true
				break
			}
		}
		if !covered {
			return true
		}
	}
	return false
}
