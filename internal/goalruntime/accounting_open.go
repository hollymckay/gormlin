package goalruntime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// ReadBoundaryGoal supplies internal callers with goal state, not a presentation-time Jobs listing
// or history repair. Keep the same active clock observation as a UI read.
func (r *Runtime) ReadBoundaryGoal(ctx context.Context, q seam.GoalReadQuery) (seam.GoalReadReply, error) {
	if r == nil || r.store == nil {
		return seam.GoalReadReply{}, fmt.Errorf("goal runtime is unavailable")
	}
	page, err := r.store.ReadGoal(ctx, q)
	if err == nil {
		for _, g := range page.Goals {
			r.noteGoalState(g.GoalID, g.State, "goal_read")
		}
	}
	return page, err
}

// Authorize the exact read before considering a repair. Never change the
// history underneath an already issued page/fragment cursor.
func exactOpen(q seam.GoalReadQuery, page seam.GoalReadReply) bool {
	if q.GoalID == "" || page.Projection != seam.GoalReadDetail {
		return false
	}
	if page.History != nil {
		h := page.History
		return q.History != nil && q.History.Cursor == "" && h.Mode == seam.GoalHistoryRecordsMode && h.GoalID == q.GoalID && h.GoalState != seam.GoalPaused
	}
	return len(page.Goals) == 1 && page.Goals[0].GoalID == q.GoalID && page.Goals[0].State != seam.GoalPaused
}

func (r *Runtime) reconcileOpenedGoal(ctx context.Context, q seam.GoalReadQuery) (changed bool) {
	start := time.Now()
	var failures []error
	inputs, err := r.store.AttributionInputs(ctx, q.PrincipalID, q.GoalID)
	defer func() {
		attrs := []any{"module", "goals", "goal_id", q.GoalID, "children", len(inputs.Candidates), "changed", changed, "elapsed_ms", time.Since(start).Milliseconds()}
		if len(failures) > 0 {
			slog.Warn("goal accounting on open incomplete", append(attrs, "failed", len(failures), "cause", failures[0].Error(), "effect", "saved evidence retained; retry on next open")...)
		} else {
			slog.Info("goal accounting checked on open", attrs...)
		}
	}()
	if err != nil {
		failures = append(failures, err)
		return false
	}
	if inputs.Principal == "" {
		return false
	}
	for _, c := range inputs.Candidates {
		if err := ctx.Err(); err != nil {
			failures = append(failures, err)
			return changed
		}
		added, err := r.reconcileChildAttribution(ctx, c, inputs)
		changed = changed || added
		if err != nil {
			failures = append(failures, err)
		}
	}
	if r.usage == nil {
		return changed
	}
	receipts, err := r.store.CompletionAccountingReceiptsForGoal(ctx, q.GoalID, false)
	if err != nil {
		failures = append(failures, err)
		return changed
	}
	if len(receipts) == 0 {
		return changed
	}
	view, err := r.store.CompletionInputs(ctx, inputs.Principal, q.GoalID)
	if err != nil {
		failures = append(failures, err)
		return changed
	}
	for _, receipt := range receipts {
		// Unlike a live terminal notification, a read isn't new evidence.
		// Even a provisional snapshot stands unless canonical usage advanced.
		saved, err := r.store.LatestCompletion(ctx, q.GoalID, receipt.ReceiptID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		var ids []seam.OpaqueID
		for _, m := range view.UsageMemberships {
			if m.GoalRevision <= receipt.Revision {
				ids = append(ids, m.AttemptID)
			}
		}
		usage, err := r.usage.AttemptsByID(ctx, ids)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if len(usage) < len(ids) {
			failures = append(failures, fmt.Errorf("canonical usage unavailable for %d of %d linked requests", len(ids)-len(usage), len(ids)))
		}
		// Unallocated rows only append. A shorter or different prefix
		// is not positive evidence against the saved accounting.
		old, now := saved.Accounting.UnallocatedAttemptIDs, view.UnallocatedUsageAttemptIDs
		if len(now) < len(old) || !slices.Equal(now[:len(old)], old) {
			failures = append(failures, fmt.Errorf("unallocated usage evidence changed for receipt %s", receipt.ReceiptID))
			continue
		}
		if !missingUsage(saved, usage) && len(now) == len(old) {
			continue
		}
		latest, err := r.RecordCompletionAccounting(ctx, inputs.Principal, q.GoalID, receipt.ReceiptID, true)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		changed = changed || latest.SnapshotID != saved.SnapshotID
	}
	return changed
}

func missingUsage(saved seam.GoalAccountingSnapshot, usage []seam.UsageAttemptView) bool {
	old := make(map[seam.OpaqueID]*seam.GoalAttemptAccounting, len(saved.Accounting.Attempts))
	for i := range saved.Accounting.Attempts {
		a := &saved.Accounting.Attempts[i]
		old[a.Membership.AttemptID] = a
	}
	for _, u := range usage {
		a, ok := old[u.Attribution.AttemptID]
		if !ok || a.Outcome == "unavailable" || u.FinishedAt != nil && a.FinishedAt == nil || u.EvidenceCount > a.EvidenceCount ||
			u.Coverage == "complete" && a.Coverage != "complete" || u.NoEffectQualified && !a.NoEffectQualified ||
			u.LastObservedAt != nil && (a.LastObservedAt == nil || u.LastObservedAt.After(*a.LastObservedAt)) {
			return true
		}
	}
	return false
}
