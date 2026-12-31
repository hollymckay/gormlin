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
	owner, ok := s.attemptOwnerOf(attempt)
	if !ok {
		if err := s.indexWorking(ctx); err != nil {
			return nil, err
		}
		if err := s.indexLinks(ctx, "attempt", attempt); err != nil {
			return nil, err
		}
		owner, ok = s.attemptOwnerOf(attempt)
	}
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
	g, err := s.selected(ctx, job, "receipts")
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
	job, err := s.readJob(goalID)
	if err != nil {
		return nil, err
	}
	g, err := s.selected(ctx, job, "receipts", "memberships", "children", "unallocated", accountingList)
	if err != nil {
		return nil, err
	}
	receipts := completionReceipts(g)
	if !missingOnly {
		return receipts, nil
	}
	return slices.DeleteFunc(receipts, g.settled), nil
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
	// This compatibility page is for staged, live requests only. A saved
	// snapshot (including provisional) is never a startup obligation.
	goals := s.stagedAccounting()
	out := seam.GoalAccountingRecoveryPage{}
	var last goalRow
	for _, g := range goals {
		if g.owes&oweAccounting == 0 {
			continue
		}
		if afterID != "" && !afterGoalCursor(g.created, string(g.id), afterTime, afterID) {
			continue
		}
		if len(out.Goals) == limit {
			out.NextCursor = encodeCursor(stamp(last.created), string(last.id))
			break
		}
		out.Goals = append(out.Goals, seam.GoalAccountingRecoveryTarget{GoalID: g.id, PrincipalID: g.principal})
		last = g
	}
	return out, nil
}

// CompletionInputs excludes past snapshots: only a replay without new
// evidence needs the actual saved record, and only for this receipt.
func (s *Store) CompletionInputs(ctx context.Context, principal, id seam.OpaqueID) (seam.GoalView, error) {
	job, err := s.readJob(id)
	if err != nil {
		return seam.GoalView{}, err
	}
	g, err := s.selected(ctx, job, "specs", "receipts", "memberships", "children", "unallocated")
	if err != nil {
		return seam.GoalView{}, err
	}
	if principal != "" && g.body.PrincipalID != principal {
		return seam.GoalView{}, fmt.Errorf("goals: completion goal unavailable")
	}
	return g.detailView(), nil
}
func (s *Store) LatestCompletion(ctx context.Context, id, receipt seam.OpaqueID) (seam.GoalAccountingSnapshot, error) {
	job, err := s.readJob(id)
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	g, err := s.selected(ctx, job, accountingList)
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	for i := len(g.body.Accounting) - 1; i >= 0; i-- {
		if g.body.Accounting[i].CompletionReceiptID == receipt {
			return s.snapshotAt(g, i)
		}
	}
	return seam.GoalAccountingSnapshot{}, nil
}
