package goals

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func startupResumeReceipt(g *goal) *seam.GoalReceipt {
	if g.body.State != seam.GoalActive || g.body.StartupResumeReceipt == "" {
		return nil
	}
	for i := len(g.body.Receipts) - 1; i >= 0; i-- {
		if r := g.body.Receipts[i]; r.ReceiptID == g.body.StartupResumeReceipt && r.Action == seam.GoalResume {
			return &r
		}
	}
	return nil
}

// StartupResumeCurrent lets a scheduled consumer verify that this saved
// Resume still owns the kickoff before doing any conversation work.
func (s *Store) StartupResumeCurrent(ctx context.Context, goalID, receiptID seam.OpaqueID) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	g, err := s.loadForUpdate(goalID)
	if isMissingGoal(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	receipt := startupResumeReceipt(g)
	if receipt == nil && g.body.State == seam.GoalActive && g.body.StartupResumeReceipt == receiptID {
		return false, fmt.Errorf("goals: goal %s has no saved startup resume receipt %s", goalID, receiptID)
	}
	return receipt != nil && receipt.ReceiptID == receiptID, nil
}

// FinishStartupResume retires the matching startup intent after the normal
// continuation owner has handled it. Later lifecycle commands own their state.
func (s *Store) FinishStartupResume(goalID, receiptID seam.OpaqueID) error {
	err := s.mutate(goalID, func(g *goal) error {
		if g.body.StartupResumeReceipt != receiptID {
			return errNothingToSave
		}
		g.body.StartupResumeReceipt = ""
		return nil
	})
	if err == errNothingToSave || isMissingGoal(err) {
		return nil
	}
	return err
}
