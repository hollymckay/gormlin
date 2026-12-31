package goalruntime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jeffpierce/gormlin/internal/goals"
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
		scope := completionView(view, receipt.Revision)
		usage, err := r.usage.AttemptsByID(ctx, scope.UsageAttemptIDs)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		// Unallocated rows only append. A shorter or different prefix
		// is not positive evidence against the saved accounting.
		old, now := saved.Accounting.UnallocatedAttemptIDs, view.UnallocatedUsageAttemptIDs
		if len(now) < len(old) || !slices.Equal(now[:len(old)], old) {
			failures = append(failures, fmt.Errorf("unallocated usage evidence changed for receipt %s", receipt.ReceiptID))
			continue
		}
		// Use this observation, not a second canonical read. Only value new
		// evidence; replaying an unchanged request can lose its captured cost.
		prior, delta, missing := usageChanges(scope, saved, usage)
		if missing > 0 {
			failures = append(failures, fmt.Errorf("neither saved nor canonical usage available for %d of %d linked requests", missing, len(scope.UsageMemberships)))
		}
		if len(delta) == 0 && len(now) == len(old) {
			continue
		}
		values, priceErr := r.valueUsage(ctx, delta)
		if priceErr != nil {
			failures = append(failures, priceErr)
		}
		rows := accountingAttempts(scope.UsageMemberships, delta, values)
		retained, advanced := 0, 0
		for i := range rows {
			row := &rows[i]
			if a := prior[row.Membership]; a != nil && goals.LosesAttemptEvidence(a, row) {
				*row = *a
				retained++
			} else if row.Outcome != "unavailable" {
				advanced++
			}
		}
		if advanced < len(delta) {
			failures = append(failures, fmt.Errorf("kept saved evidence over %d weaker observations for receipt %s", len(delta)-advanced, receipt.ReceiptID))
		}
		if advanced == 0 && len(now) == len(old) {
			continue
		}
		accounting := summarizeAccounting(scope, rows, time.Now().UTC())
		accounting.ElapsedSeconds = saved.Accounting.ElapsedSeconds
		if accounting.ElapsedSeconds == nil {
			accounting.ElapsedSeconds = r.activeSeconds(scope)
		}
		if priceErr != nil {
			accounting.Reason = "canonical usage is available; pricing valuation read failed"
		}
		latest, err := r.saveCompletion(ctx, inputs.Principal, receipt, scope, accounting, true)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if latest.SnapshotID == saved.SnapshotID {
			failures = append(failures, fmt.Errorf("accounting update did not supersede saved evidence for receipt %s", receipt.ReceiptID))
			continue
		}
		changed = true
		slog.Info("goal accounting merged on open", "module", "goals", "goal_id", q.GoalID, "receipt_id", receipt.ReceiptID,
			"snapshot_id", latest.SnapshotID, "retained", retained, "advanced", advanced, "unavailable", missing, "unallocated", len(now), "state", latest.State)
	}
	return changed
}

func usageChanges(scope seam.GoalView, saved seam.GoalAccountingSnapshot, usage []seam.UsageAttemptView) (map[seam.GoalUsageMembership]*seam.GoalAttemptAccounting, []seam.UsageAttemptView, int) {
	prior := make(map[seam.GoalUsageMembership]*seam.GoalAttemptAccounting, len(saved.Accounting.Attempts))
	for i := range saved.Accounting.Attempts {
		a := &saved.Accounting.Attempts[i]
		if a.Outcome != "unavailable" {
			prior[a.Membership] = a
		}
	}
	byID := make(map[seam.OpaqueID]*seam.UsageAttemptView, len(usage))
	for i := range usage {
		byID[usage[i].Attribution.AttemptID] = &usage[i]
	}
	var delta []seam.UsageAttemptView
	missing := 0
	for _, m := range scope.UsageMemberships {
		a, u := prior[m], byID[m.AttemptID]
		if u == nil || u.Outcome == "unavailable" {
			if a == nil {
				missing++
			}
			continue
		}
		if a == nil || u.FinishedAt != nil && a.FinishedAt == nil || u.EvidenceCount > a.EvidenceCount ||
			u.Coverage == "complete" && a.Coverage != "complete" || u.NoEffectQualified && !a.NoEffectQualified ||
			u.LastObservedAt != nil && (a.LastObservedAt == nil || u.LastObservedAt.After(*a.LastObservedAt)) {
			delta = append(delta, *u)
		}
	}
	return prior, delta, missing
}
