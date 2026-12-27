package goalruntime

import (
	"context"
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *Runtime) notifyAccountingChange(ctx context.Context, goal seam.OpaqueID) {
	if r != nil && goal != "" && r.accountingChangeObserver != nil {
		r.accountingChangeObserver(ctx, goal)
	}
}

func (r *Runtime) ObserveUsageAttemptChange(ctx context.Context, attempt seam.OpaqueID) error {
	if r == nil || r.store == nil || attempt == "" {
		return fmt.Errorf("goal accounting observer requires an exact attempt")
	}
	if r.usage == nil {
		return nil
	}
	views, err := r.usage.AttemptsByID(ctx, []seam.OpaqueID{attempt})
	if err != nil {
		return err
	}
	if len(views) == 0 || views[0].FinishedAt == nil {
		return nil
	}
	refs, err := r.store.CompletionAccountingReceiptsForAttempt(ctx, attempt)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err = r.RecordCompletionAccounting(ctx, ref.PrincipalID, ref.GoalID, ref.ReceiptID, true); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) ObserveGoalAccountingChange(ctx context.Context, principal, goal seam.OpaqueID) error {
	if r == nil || r.store == nil || goal == "" {
		return fmt.Errorf("goal accounting observer requires a goal")
	}
	receipts, err := r.store.CompletionAccountingReceiptsForGoal(ctx, goal, false)
	if err != nil {
		return err
	}
	var failures []error
	for _, receipt := range receipts {
		if _, err = r.RecordCompletionAccounting(ctx, principal, goal, receipt.ReceiptID, true); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r *Runtime) ReconcileCompletionAccountingPage(ctx context.Context, cursor string, limit int) (string, error) {
	if r == nil || r.store == nil {
		return "", fmt.Errorf("goal accounting recovery requires an available store")
	}
	page, err := r.store.CompletedAccountingRecoveryPage(ctx, cursor, limit)
	if err != nil {
		return "", err
	}
	var failures []error
	for _, target := range page.Goals {
		receipts, readErr := r.store.CompletionAccountingReceiptsForGoal(ctx, target.GoalID, true)
		if readErr != nil {
			failures = append(failures, readErr)
			continue
		}
		for _, receipt := range receipts {
			if _, readErr = r.RecordCompletionAccounting(ctx, target.PrincipalID, target.GoalID, receipt.ReceiptID, true); readErr != nil {
				failures = append(failures, readErr)
			}
		}
	}
	return page.NextCursor, errors.Join(failures...)
}
