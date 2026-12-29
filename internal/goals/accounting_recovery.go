package goals

import (
	"context"
	"fmt"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func completionReceipts(g *goal) []seam.GoalReceipt {
	var out []seam.GoalReceipt
	for _, r := range g.body.Receipts {
		if r.Action == seam.GoalComplete && r.State == seam.GoalCompleted {
			out = append(out, r)
		}
	}
	return out
}

// CompletionAccountingReceiptsForAttempt resolves exact memberships and
// completed receipts whose revision includes each membership.
func (s *Store) CompletionAccountingReceiptsForAttempt(ctx context.Context, attempt seam.OpaqueID) ([]seam.GoalCompletionAccountingRef, error) {
	if s == nil || s.homes == nil || attempt == "" {
		return nil, fmt.Errorf("goals: exact usage attempt is required")
	}
	if err := s.ensureAttributionIndex(); err != nil {
		return nil, err
	}
	owner, ok := s.attemptOwnerOf(attempt)
	if !ok {
		return nil, nil
	}
	job, err := s.readJob(owner.goal)
	if isMissingGoal(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g, err := s.hist.selected(job, "receipts")
	if err != nil {
		return nil, err
	}
	refs := make([]seam.GoalCompletionAccountingRef, 0)
	seen := make(map[seam.OpaqueID]bool)
	for _, receipt := range completionReceipts(g) {
		if receipt.Revision < owner.revision || seen[receipt.ReceiptID] {
			continue
		}
		seen[receipt.ReceiptID] = true
		refs = append(refs, seam.GoalCompletionAccountingRef{PrincipalID: g.body.PrincipalID, GoalID: g.id(), ReceiptID: receipt.ReceiptID, CompletionRevision: receipt.Revision, MembershipRevision: owner.revision})
	}
	return refs, nil
}

func (s *Store) CompletionAccountingReceiptsForGoal(ctx context.Context, goalID seam.OpaqueID, missingOnly bool) ([]seam.GoalReceipt, error) {
	if s == nil || s.homes == nil || goalID == "" {
		return nil, fmt.Errorf("goals: goal is required")
	}
	g, err := s.load(goalID)
	if err != nil {
		return nil, err
	}
	receipts := completionReceipts(g)
	if !missingOnly {
		return receipts, nil
	}
	// Startup repairs only a crash between completion and its first save.
	return slices.DeleteFunc(receipts, func(r seam.GoalReceipt) bool {
		for _, saved := range g.body.Accounting {
			if saved.CompletionReceiptID == r.ReceiptID {
				s.log.Debug("goal usage already saved at startup", "module", "goals", "goal_id", goalID, "receipt_id", r.ReceiptID)
				return true
			}
		}
		return false
	}), nil
}

// CompletedAccountingRecoveryPage walks only queued settlements in stable keyset
// order. The caller owns the background lifetime and repeats until cursor empty.
func (s *Store) CompletedAccountingRecoveryPage(ctx context.Context, cursor string, limit int) (seam.GoalAccountingRecoveryPage, error) {
	if s == nil || s.homes == nil {
		return seam.GoalAccountingRecoveryPage{}, fmt.Errorf("goals: authority unavailable")
	}
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > maxGoalPage {
		return seam.GoalAccountingRecoveryPage{}, fmt.Errorf("goals: recovery page size must be between 1 and %d", maxGoalPage)
	}
	afterTime, afterID, err := decodeCursor(cursor)
	if err != nil {
		return seam.GoalAccountingRecoveryPage{}, err
	}
	goals, err := s.pendingGoals()
	if err != nil {
		return seam.GoalAccountingRecoveryPage{}, err
	}
	out := seam.GoalAccountingRecoveryPage{}
	var last *goal
	for _, g := range goals {
		if (g.body.State != seam.GoalCompleted && g.body.State != seam.GoalStopped) || (afterID != "" && !afterGoalCursor(g.job.CreatedAt, string(g.id()), afterTime, afterID)) {
			continue
		}
		if len(out.Goals) == limit {
			out.NextCursor = encodeCursor(stamp(last.job.CreatedAt), string(last.id()))
			break
		}
		out.Goals = append(out.Goals, seam.GoalAccountingRecoveryTarget{GoalID: g.id(), PrincipalID: g.body.PrincipalID})
		last = g
	}
	return out, nil
}
