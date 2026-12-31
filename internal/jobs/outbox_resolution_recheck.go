package jobs

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PendingHeldJobResultParentChecks counts final holds whose parent has not yet
// been proven ended or gone. It never puts them back in the delivery outbox.
func (s *Store) PendingHeldJobResultParentChecks(ctx context.Context) (int, error) {
	pending, _, err := s.checkHeldParents(ctx, false)
	return pending, err
}

func (s *Store) SettleEndedHeldJobResults(ctx context.Context) (int, error) {
	_, settled, err := s.checkHeldParents(ctx, true)
	return settled, err
}

// Parent checks must reach final holds even beyond the delivery queue cap.
// A retryable hold is still owed a delivery attempt (held_review B2).
func (s *Store) checkHeldParents(ctx context.Context, settle bool) (pending, settled int, err error) {
	ids, err := s.resultRecoveryIDs()
	if err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return pending, settled, err
		}
		row, err := s.readRecoveryResult(id)
		if err != nil {
			return pending, settled, err
		}
		if !finalResultHold(row.Delivery) {
			continue
		}
		ended, _, err := s.checkHeldParent(ctx, row, settle, nil)
		if err != nil {
			return pending, settled, err
		}
		if !ended {
			pending++
		} else if settle {
			settled++
		}
	}
	return pending, settled, nil
}

// Only a failed read should arm a retry. A parent known to be active, or one
// with no lifecycle evidence, waits for a change or an operator decision.
func (s *Store) checkHeldParent(ctx context.Context, row body, settle bool, notices *[]func()) (ended, retry bool, err error) {
	status, retry := s.readParentStatus(ctx, row.Delivery.Result.Parent)
	ended = status.State == seam.JobResultParentEnded || status.State == seam.JobResultParentConversationGone
	if settle && ended {
		err = s.settleParentEnded(ctx, row, status, notices)
	}
	return ended, retry, err
}
