package usage

import (
	"context"
	"errors"
	"math"
	"math/big"
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const timePolicyCandidateLimit = 10000

type timeInterval struct{ start, end time.Time }

func validTimePolicyQuery(q seam.TimePolicyQuery) error {
	s := q.Scope
	legacy := s.ModelBindingID != "" && s.VendorModelID == "" && s.ExecutionMode == ""
	routeModel := s.ModelBindingID == "" && s.VendorModelID != "" && s.ExecutionMode.Valid()
	if s.AccountID == "" || s.RouteInstanceID == "" || s.BillingLaneID == "" || s.IntendedClass == "" || (!legacy && !routeModel) {
		return errors.New("time policy summary requires an exact legacy binding or route/model/mode, plus account, route, billing lane and intended class")
	}
	if q.WindowStart.IsZero() || q.WindowEnd.IsZero() || !q.WindowStart.Before(q.WindowEnd) {
		return errors.New("time policy summary requires a positive UTC window")
	}
	_, startOffset := q.WindowStart.Zone()
	_, endOffset := q.WindowEnd.Zone()
	if startOffset != 0 || endOffset != 0 {
		return errors.New("time policy summary window must use UTC")
	}
	return nil
}

func (s *Store) TimePolicySummary(ctx context.Context, q seam.TimePolicyQuery) (seam.TimePolicySummary, error) {
	asOf := time.Now().UTC()
	if !seam.ValidCeilingPeriod(q.Period) {
		return seam.TimePolicySummary{TimePolicyQuery: q, AsOf: asOf, Gaps: []seam.TimePolicyGap{}}, errPolicyQueryPeriod
	}
	q = q.InPeriod(asOf)
	out := seam.TimePolicySummary{TimePolicyQuery: q, WarnOnly: seam.TimeLimitWarnsOnly(q.Scope), AsOf: asOf, Gaps: []seam.TimePolicyGap{}}
	if err := validTimePolicyQuery(q); err != nil {
		return out, err
	}
	return s.timePolicySummary(ctx, q, asOf)
}

// timePolicySummary is reusable by the admission writer.
func (s *Store) timePolicySummary(ctx context.Context, q seam.TimePolicyQuery, asOf time.Time) (seam.TimePolicySummary, error) {
	started := time.Now()
	out := seam.TimePolicySummary{TimePolicyQuery: q, WarnOnly: seam.TimeLimitWarnsOnly(q.Scope), AsOf: asOf.UTC(), Gaps: []seam.TimePolicyGap{}}
	if err := validTimePolicyQuery(q); err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !out.AsOf.After(q.WindowStart) {
		out.Complete = true
		s.log.Info("usage: time policy summary read", "module", "usage", "account_id", q.Scope.AccountID, "route_instance_id", q.Scope.RouteInstanceID, "model_binding_id", q.Scope.ModelBindingID, "vendor_model_id", q.Scope.VendorModelID, "execution_mode", q.Scope.ExecutionMode, "billing_lane_id", q.Scope.BillingLaneID, "intended_class", q.Scope.IntendedClass, "window_start", q.WindowStart.UTC(), "window_end", q.WindowEnd.UTC(), "period", q.Period, "as_of", out.AsOf, "scanned_attempts", 0, "qualified_intervals", 0, "open_intervals", 0, "no_effect_attempts", 0, "elapsed_milliseconds", 0, "gap_reasons", 0, "has_more", false, "complete", true, "read_duration_ms", time.Since(started).Milliseconds())
		return out, nil
	}
	effectiveEnd := q.WindowEnd
	if asOf.Before(effectiveEnd) {
		effectiveEnd = asOf
	}
	intervalView := func(e *entry) seam.UsageAttemptView {
		return seam.UsageAttemptView{Attribution: e.attribution(), FinishedAt: &e.Finished, DispatchedAt: e.Dispatch}
	}
	refs := s.attempts.selectRefs(func(k segment, r location) bool {
		e := k.entry(r)
		return !e.Finished.Before(q.WindowStart.Add(-time.Second)) && timeCandidate(intervalView(&e), q, effectiveEnd)
	}, func(st *attemptState) bool { return timeCandidate(st.view, q, effectiveEnd) })
	orderRefs(refs)
	refs, headErr := s.policyHead(ctx, refs, timePolicyCandidateLimit, &priorSpend{}, nil)
	if headErr != nil {
		return out, headErr
	}
	intervals := make([]timeInterval, 0, 16)
	gaps := map[string]*timeGapAccumulator{}
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		var v seam.UsageAttemptView
		if ref.live != nil {
			v = ref.live.view
		} else {
			v = intervalView(ref.disk)
		}
		gap := func(reason string) {
			var id seam.OpaqueID
			if g := gaps[reason]; g == nil || len(g.samples) < 5 {
				id = s.attempts.referenceID(ctx, ref)
			}
			addTimeGap(gaps, reason, id)
		}
		if out.ScannedAttempts == timePolicyCandidateLimit {
			out.HasMore = true
			gap("candidate_bound")
			break
		}
		out.ScannedAttempts++
		if v.FinishedAt != nil && !v.FinishedAt.IsZero() && !v.FinishedAt.After(q.WindowStart) {
			continue
		}
		if v.DispatchedAt != nil && !v.DispatchedAt.Before(effectiveEnd) {
			continue
		}
		if ref.disk != nil && ref.disk.row.size&emptyOperationBit != 0 || ref.live != nil && (v.Attribution.AttemptID == "" || v.Attribution.OperationID == "") {
			gap("ambiguous_attempt_identity")
			continue
		}
		if !sameScope(v.Attribution, q.Scope) {
			gap("attempt_scope_unqualified")
			continue
		}
		if v.NoEffectQualified {
			if v.DispatchedAt != nil {
				gap("no_effect_attempt_has_dispatch")
				continue
			}
			if v.FinishedAt != nil && !v.FinishedAt.Before(q.WindowStart) && v.FinishedAt.Before(effectiveEnd) {
				out.NoEffectAttempts++
			}
			continue
		}
		if v.DispatchedAt == nil {
			gap("dispatch_boundary_missing")
			continue
		}
		start := *v.DispatchedAt
		end, open, reason, err := s.timePolicyIntervalEnd(ctx, v, asOf)
		if err != nil {
			return out, err
		}
		if reason != "" {
			gap(reason)
			continue
		}
		if end.After(asOf) {
			end = asOf
		}
		if !end.After(start) || !start.Before(q.WindowEnd) || !end.After(q.WindowStart) {
			continue
		}
		if start.Before(q.WindowStart) {
			start = q.WindowStart
		}
		if end.After(q.WindowEnd) {
			end = q.WindowEnd
		}
		if end.After(start) {
			intervals = append(intervals, timeInterval{start, end})
			if open {
				out.OpenIntervals++
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	ms, count := unionMilliseconds(intervals)
	if ms.Cmp(big.NewInt(math.MaxInt64)) > 0 {
		return out, errors.New("time policy elapsed measurement exceeds representable range")
	}
	out.ElapsedMilliseconds = ms.Int64()
	out.QualifiedIntervals = count
	out.Gaps = finishTimeGaps(gaps)
	out.Complete = !out.HasMore && len(out.Gaps) == 0
	gapReasons := make([]string, 0, len(out.Gaps))
	for _, gap := range out.Gaps {
		gapReasons = append(gapReasons, gap.Reason)
	}
	s.log.Info("usage: time policy summary read", "module", "usage", "account_id", q.Scope.AccountID, "route_instance_id", q.Scope.RouteInstanceID, "model_binding_id", q.Scope.ModelBindingID, "vendor_model_id", q.Scope.VendorModelID, "execution_mode", q.Scope.ExecutionMode, "billing_lane_id", q.Scope.BillingLaneID, "intended_class", q.Scope.IntendedClass, "window_start", q.WindowStart.UTC(), "window_end", q.WindowEnd.UTC(), "period", q.Period, "as_of", out.AsOf, "scanned_attempts", out.ScannedAttempts, "qualified_intervals", out.QualifiedIntervals, "open_intervals", out.OpenIntervals, "no_effect_attempts", out.NoEffectAttempts, "elapsed_milliseconds", out.ElapsedMilliseconds, "gap_reasons", gapReasons, "has_more", out.HasMore, "complete", out.Complete, "read_duration_ms", time.Since(started).Milliseconds())
	return out, nil
}

func (s *Store) timePolicyIntervalEnd(ctx context.Context, v seam.UsageAttemptView, asOf time.Time) (time.Time, bool, string, error) {
	start := *v.DispatchedAt
	if v.FinishedAt != nil {
		if v.FinishedAt.Before(start) {
			return time.Time{}, false, "invalid_dispatch_order", nil
		}
		return *v.FinishedAt, false, "", nil
	}
	if s.timeActivity == nil {
		return time.Time{}, false, "activity_authority_unavailable", nil
	}
	active, err := s.timeActivity.IsUsageAttemptActive(ctx, v.Attribution.OperationID, v.Attribution.AttemptID)
	if err != nil {
		return time.Time{}, false, "", err
	}
	if !active {
		return time.Time{}, false, "open_attempt_not_current", nil
	}
	if asOf.Before(start) {
		return asOf, false, "", nil
	}
	return asOf, true, "", nil
}

func unionMilliseconds(intervals []timeInterval) (*big.Int, int) {
	if len(intervals) == 0 {
		return new(big.Int), 0
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].start.Before(intervals[j].start) })
	start, end, count := intervals[0].start, intervals[0].end, 0
	total := new(big.Int)
	add := func(a, b time.Time) {
		sec := new(big.Int).Sub(big.NewInt(b.Unix()), big.NewInt(a.Unix()))
		sec.Mul(sec, big.NewInt(int64(time.Second)))
		ns := new(big.Int).Add(sec, big.NewInt(int64(b.Nanosecond()-a.Nanosecond())))
		total.Add(total, ns)
	}
	for _, in := range intervals[1:] {
		if !in.start.After(end) {
			if in.end.After(end) {
				end = in.end
			}
			continue
		}
		add(start, end)
		count++
		start, end = in.start, in.end
	}
	add(start, end)
	count++
	return total.Quo(total, big.NewInt(int64(time.Millisecond))), count
}

type timeGapAccumulator struct {
	count   int
	samples []seam.OpaqueID
}

func addTimeGap(gaps map[string]*timeGapAccumulator, reason string, id seam.OpaqueID) {
	g := gaps[reason]
	if g == nil {
		g = &timeGapAccumulator{}
		gaps[reason] = g
	}
	g.count++
	if len(g.samples) < 5 && id != "" {
		g.samples = append(g.samples, id)
	}
}

func finishTimeGaps(gaps map[string]*timeGapAccumulator) []seam.TimePolicyGap {
	reasons := make([]string, 0, len(gaps))
	for reason := range gaps {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	out := make([]seam.TimePolicyGap, 0, len(reasons))
	for _, reason := range reasons {
		g := gaps[reason]
		out = append(out, seam.TimePolicyGap{Reason: reason, AttemptCount: g.count, SampleAttemptIDs: g.samples})
	}
	return out
}

var _ seam.TimePolicyReader = (*Store)(nil)
