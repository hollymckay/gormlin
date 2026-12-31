package goalruntime

import (
	"context"
	"strconv"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// One open can reconcile several receipts. Don't reslice their shared inputs in place.
func completionView(view seam.GoalView, revision uint64) seam.GoalView {
	view.Revision = revision
	memberships := view.UsageMemberships
	view.UsageMemberships = make([]seam.GoalUsageMembership, 0, len(memberships))
	for _, m := range memberships {
		if m.GoalRevision <= revision {
			view.UsageMemberships = append(view.UsageMemberships, m)
		}
	}
	view.UsageAttemptIDs = membershipIDs(view.UsageMemberships)
	return view
}

func (r *Runtime) saveCompletion(ctx context.Context, principal seam.OpaqueID, receiptView seam.GoalReceipt, view seam.GoalView, accounting *seam.GoalAccountingView, settlementObserved bool) (seam.GoalAccountingSnapshot, error) {
	state := "provisional"
	if accounting.ElapsedSeconds == nil {
		// A goal completed before active time was counted keeps the elapsed figure its snapshots were
		// taken with, so a replay finds the same evidence and appends no new snapshot.
		elapsed := strconv.FormatInt(int64(receiptView.CreatedAt.Sub(view.CreatedAt).Seconds()), 10)
		accounting.ElapsedSeconds = &elapsed
	}
	reason := "completion claim recorded before terminal usage settlement"
	if settlementObserved {
		if ready, why := r.completionAccountingReady(ctx, principal, receiptView, view, *accounting); ready {
			state, reason = "settled", why
		} else {
			reason = why
		}
	}
	fingerprint, err := accountingFingerprint(*accounting, state)
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	return r.store.AppendGoalAccountingSnapshot(ctx, seam.GoalAccountingSnapshot{GoalID: view.GoalID, CompletionReceiptID: receiptView.ReceiptID, GoalRevision: receiptView.Revision,
		EvidenceFingerprint: fingerprint, State: state, Reason: reason, Accounting: *accounting})
}
