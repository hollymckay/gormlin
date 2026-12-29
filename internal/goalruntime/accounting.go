package goalruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (r *Runtime) accountingView(ctx context.Context, view seam.GoalView, at time.Time) *seam.GoalAccountingView {
	out := &seam.GoalAccountingView{ObservedAt: at, GoalRevision: view.Revision, Coverage: "unavailable", Reason: "canonical usage authority is not composed",
		Attempts: []seam.GoalAttemptAccounting{}, RoleTotals: []seam.GoalRoleAccounting{}, Breakdowns: []seam.GoalIdentityAccounting{}, Spend: []seam.GoalSpendAccounting{},
		UnallocatedAttemptIDs: append([]seam.OpaqueID{}, view.UnallocatedUsageAttemptIDs...), Efficiency: seam.GoalEfficiencyAccounting{State: "separate", Reason: "Efficiency assessments are available in the separate goal efficiency view."}}
	// Elapsed time is the goal's active time (active_time.go), the number its elapsed-time budget counts.
	active := r.activeSeconds(view)
	out.ElapsedSeconds = active
	ids := membershipIDs(view.UsageMemberships)
	if r.usage == nil {
		return out
	}
	attempts, err := r.usage.AttemptsByID(ctx, ids)
	if err != nil {
		out.Reason = "canonical usage authority read failed"
		return out
	}
	values := seam.UsageValuationReply{Attempts: []seam.UsageAttemptValuation{}}
	pricingUnavailable := false
	if r.valuator != nil && len(attempts) > 0 {
		capturedValuator, ok := r.valuator.(seam.UsageCapturedValuator)
		if !ok {
			pricingUnavailable = true
		} else {
			values, err = capturedValuator.ValueCapturedAttempts(ctx, attempts)
		}
		if err != nil {
			pricingUnavailable = true
			values = seam.UsageValuationReply{Attempts: []seam.UsageAttemptValuation{}}
		}
	}
	out = makeAccounting(view, attempts, values, at)
	out.ElapsedSeconds = active
	if pricingUnavailable {
		out.Reason = "canonical usage is available; pricing valuation read failed"
	}
	return out
}

func makeAccounting(view seam.GoalView, attempts []seam.UsageAttemptView, values seam.UsageValuationReply, at time.Time) *seam.GoalAccountingView {
	out := &seam.GoalAccountingView{ObservedAt: at, GoalRevision: view.Revision, Coverage: "complete", Attempts: []seam.GoalAttemptAccounting{},
		RoleTotals: []seam.GoalRoleAccounting{}, Breakdowns: []seam.GoalIdentityAccounting{}, Spend: []seam.GoalSpendAccounting{}, UnallocatedAttemptIDs: append([]seam.OpaqueID{}, view.UnallocatedUsageAttemptIDs...),
		Efficiency: seam.GoalEfficiencyAccounting{State: "separate", Reason: "Efficiency assessments are available in the separate goal efficiency view."}}
	if len(view.UsageMemberships) == 0 && len(view.UnallocatedUsageAttemptIDs) == 0 {
		out.Coverage = "unavailable"
		out.Reason = "goal has no attributed usage attempts"
		out.RoleTotals = []seam.GoalRoleAccounting{{WorkRole: "primary", Coverage: "unavailable"}, {WorkRole: "delegated", Coverage: "unavailable"}}
		out.Spend = spendSummaries(out.Attempts, false)
		return out
	}
	byAttempt := make(map[seam.OpaqueID]seam.UsageAttemptView, len(attempts))
	for _, attempt := range attempts {
		byAttempt[attempt.Attribution.AttemptID] = attempt
	}
	byValue := make(map[seam.OpaqueID]seam.UsageAttemptValuation, len(values.Attempts))
	for _, value := range values.Attempts {
		byValue[value.AttemptID] = value
	}
	type identityKey struct {
		role, vendor   string
		account, route seam.OpaqueID
		generation     int
		model, lane    string
	}
	roleTotals := map[string][]seam.UsageCounters{"primary": {}, "delegated": {}}
	roleComplete := map[string]bool{"primary": true, "delegated": true}
	identityCounters := map[identityKey][]seam.UsageCounters{}
	identityAttempts := map[identityKey][]seam.OpaqueID{}
	allCounters := make([]seam.UsageCounters, 0, len(view.UsageMemberships))
	complete := len(view.UnallocatedUsageAttemptIDs) == 0 && len(view.UsageMemberships) > 0
	for _, membership := range view.UsageMemberships {
		if _, ok := roleTotals[membership.WorkRole]; !ok {
			roleTotals[membership.WorkRole] = []seam.UsageCounters{}
		}
		if _, ok := roleComplete[membership.WorkRole]; !ok {
			roleComplete[membership.WorkRole] = true
		}
		attempt, ok := byAttempt[membership.AttemptID]
		if !ok {
			complete = false
			roleComplete[membership.WorkRole] = false
			out.Attempts = append(out.Attempts, seam.GoalAttemptAccounting{Membership: membership, Outcome: "unavailable", Coverage: "unavailable", Valuations: []seam.UsageAttemptValuation{}})
			continue
		}
		counters := attempt.Counters
		if attempt.NoEffectQualified {
			counters = zeroCounters()
		}
		item := seam.GoalAttemptAccounting{Membership: membership, Outcome: attempt.Outcome, NoEffectQualified: attempt.NoEffectQualified, Coverage: attempt.Coverage, Counters: counters, Valuations: []seam.UsageAttemptValuation{}}
		item.OperationID, item.TraceID, item.DispatchOrdinal = attempt.Attribution.OperationID, attempt.Attribution.TraceID, attempt.Attribution.DispatchOrdinal
		item.EffectAt, item.DispatchedAt, item.FinishedAt = attempt.EffectAt, attempt.DispatchedAt, attempt.FinishedAt
		item.EvidenceCount, item.FirstEvidenceID, item.LatestEvidenceID = attempt.EvidenceCount, attempt.FirstEvidenceID, attempt.LatestEvidenceID
		item.LastObservationID, item.LastObservedAt = attempt.LastObservationID, attempt.LastObservedAt
		item.UsageEvidenceClass, item.Reason = attempt.UsageEvidenceClass, attempt.Reason
		item.VendorID = attempt.Attribution.Metadata.VendorID
		item.BillingLaneID = attempt.Attribution.Metadata.BillingLaneID
		item.IntendedClass = attempt.Attribution.Metadata.IntendedClass
		binding := attempt.Attribution.SelectedBinding
		item.AccountID, item.RouteID, item.RouteGeneration, item.ModelID = binding.AccountID, binding.RouteInstanceID, binding.RouteGeneration, binding.VendorModelID
		if route := attempt.Attribution.SelectedRouteModel; route != nil {
			item.AccountID, item.RouteID, item.RouteGeneration, item.ModelID = route.AccountID, route.RouteInstanceID, route.RouteGeneration, route.VendorModelID
		}
		if value, found := byValue[membership.AttemptID]; found {
			item.Valuations = append(item.Valuations, value)
		}
		out.Attempts = append(out.Attempts, item)
		allCounters = append(allCounters, counters)
		roleTotals[membership.WorkRole] = append(roleTotals[membership.WorkRole], counters)
		key := identityKey{membership.WorkRole, item.VendorID, item.AccountID, item.RouteID, item.RouteGeneration, item.ModelID, item.BillingLaneID}
		identityCounters[key] = append(identityCounters[key], counters)
		identityAttempts[key] = append(identityAttempts[key], membership.AttemptID)
		if attempt.Coverage != "complete" && !attempt.NoEffectQualified {
			complete = false
			roleComplete[membership.WorkRole] = false
		}
	}
	out.Counters = sumCounters(allCounters)
	for _, role := range []string{"primary", "delegated"} {
		rows := roleTotals[role]
		coverage := counterCoverage(rows)
		if !roleComplete[role] && coverage == "complete" {
			coverage = "partial"
		}
		out.RoleTotals = append(out.RoleTotals, seam.GoalRoleAccounting{WorkRole: role, Counters: sumCounters(rows), Coverage: coverage})
	}
	keys := make([]identityKey, 0, len(identityCounters))
	for key := range identityCounters {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.role != b.role {
			return a.role < b.role
		}
		if a.vendor != b.vendor {
			return a.vendor < b.vendor
		}
		if a.account != b.account {
			return a.account < b.account
		}
		if a.route != b.route {
			return a.route < b.route
		}
		if a.generation != b.generation {
			return a.generation < b.generation
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return a.lane < b.lane
	})
	for _, key := range keys {
		rows := identityCounters[key]
		out.Breakdowns = append(out.Breakdowns, seam.GoalIdentityAccounting{WorkRole: key.role, VendorID: key.vendor, AccountID: key.account, RouteID: key.route,
			RouteGeneration: key.generation, ModelID: key.model, BillingLaneID: key.lane, AttemptIDs: identityAttempts[key], Counters: sumCounters(rows), Coverage: counterCoverage(rows)})
	}
	if complete {
		out.Coverage = "complete"
	} else {
		out.Coverage, out.Reason = "partial", "some attributed or explicitly unallocated attempts lack complete evidence"
	}
	out.Spend = spendSummaries(out.Attempts, len(view.UnallocatedUsageAttemptIDs) > 0)
	return out
}

func zeroCounters() seam.UsageCounters {
	zero := int64(0)
	return seam.UsageCounters{InputTokens: &zero, OutputTokens: &zero, CacheReadTokens: &zero, CacheWriteTokens: &zero,
		CacheWrite5mTokens: &zero, CacheWrite1hTokens: &zero, ReasoningTokens: &zero, TotalTokens: &zero}
}

func membershipIDs(memberships []seam.GoalUsageMembership) []seam.OpaqueID {
	ids := make([]seam.OpaqueID, 0, len(memberships))
	for _, membership := range memberships {
		ids = append(ids, membership.AttemptID)
	}
	return ids
}

func sumCounters(rows []seam.UsageCounters) seam.UsageCounters {
	return seam.UsageCounters{InputTokens: sumField(rows, func(c seam.UsageCounters) *int64 { return c.InputTokens }),
		OutputTokens:       sumField(rows, func(c seam.UsageCounters) *int64 { return c.OutputTokens }),
		CacheReadTokens:    sumField(rows, func(c seam.UsageCounters) *int64 { return c.CacheReadTokens }),
		CacheWriteTokens:   sumField(rows, func(c seam.UsageCounters) *int64 { return c.CacheWriteTokens }),
		CacheWrite5mTokens: sumField(rows, func(c seam.UsageCounters) *int64 { return c.CacheWrite5mTokens }),
		CacheWrite1hTokens: sumField(rows, func(c seam.UsageCounters) *int64 { return c.CacheWrite1hTokens }),
		ReasoningTokens:    sumField(rows, func(c seam.UsageCounters) *int64 { return c.ReasoningTokens }),
		TotalTokens:        sumField(rows, func(c seam.UsageCounters) *int64 { return c.TotalTokens })}
}

func sumField(rows []seam.UsageCounters, get func(seam.UsageCounters) *int64) *int64 {
	var total int64
	seen := false
	for _, row := range rows {
		value := get(row)
		if value == nil {
			continue
		}
		if *value < 0 || *value > int64(^uint64(0)>>1)-total {
			return nil
		}
		total += *value
		seen = true
	}
	if !seen {
		return nil
	}
	return &total
}

func counterCoverage(rows []seam.UsageCounters) string {
	if len(rows) == 0 {
		return "unavailable"
	}
	for _, row := range rows {
		if row.TotalTokens == nil {
			return "partial"
		}
	}
	return "complete"
}

func accountingFingerprint(accounting seam.GoalAccountingView, state string) (string, error) {
	accounting.ObservedAt = time.Time{}
	data, err := json.Marshal(struct {
		Revision   uint64                  `json:"revision"`
		State      string                  `json:"state"`
		Accounting seam.GoalAccountingView `json:"accounting"`
	}{accounting.GoalRevision, state, accounting})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func (r *Runtime) RecordCompletionAccounting(ctx context.Context, principal, goal, receipt seam.OpaqueID, settlementObserved bool) (seam.GoalAccountingSnapshot, error) {
	if r == nil || r.store == nil {
		return seam.GoalAccountingSnapshot{}, fmt.Errorf("goal runtime is unavailable")
	}
	receiptView, err := r.store.CompletionReceipt(ctx, principal, goal, receipt)
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	page, err := r.store.ReadGoal(ctx, seam.GoalReadQuery{GoalID: goal, PrincipalID: principal, Limit: 1})
	if err != nil {
		return seam.GoalAccountingSnapshot{}, err
	}
	if len(page.Goals) != 1 {
		return seam.GoalAccountingSnapshot{}, fmt.Errorf("exact goal is unavailable")
	}
	view := page.Goals[0]
	view.Revision = receiptView.Revision
	kept := view.UsageMemberships[:0]
	ids := make([]seam.OpaqueID, 0, len(view.UsageMemberships))
	for _, membership := range view.UsageMemberships {
		if membership.GoalRevision <= receiptView.Revision {
			kept = append(kept, membership)
			ids = append(ids, membership.AttemptID)
		}
	}
	view.UsageMemberships = kept
	// Without a usage reader or a membership there is no new evidence to
	// replace an existing snapshot. Keep the completion queued: the next
	// observation with actual usage can still settle it.
	if settlementObserved && (r.usage == nil || len(kept) == 0) {
		for i := len(view.CompletionAccounting) - 1; i >= 0; i-- {
			if saved := view.CompletionAccounting[i]; saved.CompletionReceiptID == receipt {
				return saved, nil
			}
		}
	}
	view.UsageAttemptIDs = ids
	state := "provisional"
	accounting := r.accountingView(ctx, view, time.Now().UTC())
	if accounting.ElapsedSeconds == nil {
		// A goal completed before active time was counted keeps the elapsed figure its snapshots were
		// taken with, so the boot reconcile finds the same evidence and appends no new snapshot.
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
	return r.store.AppendGoalAccountingSnapshot(ctx, seam.GoalAccountingSnapshot{GoalID: goal, CompletionReceiptID: receipt, GoalRevision: receiptView.Revision,
		EvidenceFingerprint: fingerprint, State: state, Reason: reason, Accounting: *accounting})
}
