package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) Summary(ctx context.Context, q seam.UsageSummaryRequest) (seam.UsageSummaryReply, error) {
	captured, err := s.CaptureSummary(ctx, q)
	return captured.Summary, err
}

func (s *Store) CaptureSummary(ctx context.Context, q seam.UsageSummaryRequest) (seam.UsageSummaryCapture, error) {
	captured := seam.UsageSummaryCapture{}
	if err := ctx.Err(); err != nil {
		return captured, err
	}
	readStarted := time.Now()
	now := time.Now().UTC()
	captured.Summary = seam.UsageSummaryReply{AsOf: now, Filter: q.Filter, Buckets: []seam.UsageBucket{}, Allowances: []seam.AccountAllowance{}, Attempts: []seam.UsageAttemptView{}, Providers: []seam.UsageGroup{}, Agents: []seam.UsageGroup{}, Sessions: []seam.UsageGroup{}, Live: seam.UsageLiveProjection{AsOf: now, Scope: "current_host", Reason: "live_producer_unavailable"}}
	r := &captured.Summary
	w, err := resolveCalendar(q, now, time.Local)
	if err != nil {
		return captured, err
	}
	r.WindowStart, r.WindowEnd, r.Timezone = w.start, w.end, w.label
	r.CalendarDate, r.CalendarTimezone = w.date, w.zone
	r.Lanes = []seam.UsageGroup{}
	r.Allowances = s.accountAllowances()
	limit := q.Limit
	if limit == 0 {
		limit = 25
	}
	if limit < 1 || limit > 100 {
		return captured, errors.New("usage page limit must be 1..100")
	}
	scope := queryScope(q.Filter, w)
	after, err := readCursor(q, scope)
	if err != nil {
		return captured, err
	}
	if after != nil && (after.AdmittedAt.Before(w.start) || !after.AdmittedAt.Before(w.end)) {
		return captured, errors.New("usage cursor key is outside its window; refresh first page")
	}
	// One frozen read under the book's read lock feeds every counter, bucket,
	// detail row and valuation: the window and its totals must include every
	// matching attempt, even on a high-volume day. States are shared, not
	// deep-cloned, so the read costs the answer and not a copy of the history;
	// nothing below writes to a state or to anything its view points at. The
	// detail page leaves the store, so those rows are copied.
	states := s.windowAttempts(q.Filter, w.start, w.end)
	if err := ctx.Err(); err != nil {
		return captured, err
	}
	captured.Attempts = views(states)
	groups := map[string]int{}
	providers, agents, sessions := newGroupProjection(), newGroupProjection(), newGroupProjection()
	lanes := newGroupProjection()
	nativeCoverage := newNativeTokenCoverage()
	count := 0
	hasMore := false
	for _, st := range states {
		if err := ctx.Err(); err != nil {
			return captured, err
		}
		count++
		v := st.view
		if err := nativeCoverage.add(v, st.baseline, st.cumulative); err != nil {
			return captured, err
		}
		if err := accumulate(&r.Totals, v); err != nil {
			return captured, err
		}
		// The attempt's bucket is encoded once here and its identity key is
		// carried into the totals bucket and all four group paths, so one read
		// pays for one JSON key instead of five. The error surface is unchanged:
		// the first failure still aborts the read at the same point in the loop.
		b := bucketFor(v)
		key, err := bucketKey(b)
		if err != nil {
			return captured, err
		}
		if err := addBucket(&r.Buckets, groups, v, b, key); err != nil {
			return captured, err
		}
		if err := providers.add(&r.Providers, v.Attribution.Metadata.VendorID, v, b, key); err != nil {
			return captured, err
		}
		if err := agents.add(&r.Agents, string(v.Attribution.StandingAgentID), v, b, key); err != nil {
			return captured, err
		}
		if err := sessions.add(&r.Sessions, string(v.Attribution.ConversationID), v, b, key); err != nil {
			return captured, err
		}
		if err := lanes.add(&r.Lanes, v.Attribution.Metadata.IntendedClass, v, b, key); err != nil {
			return captured, err
		}
		if behindCursor(v.Attribution, after) {
			if len(r.Attempts) < limit {
				r.Attempts = append(r.Attempts, cloneUsageData(v))
			} else {
				hasMore = true
			}
		}
	}
	if hasMore {
		r.NextCursor = writeCursor(r.Attempts[len(r.Attempts)-1].Attribution, scope)
	}
	nativeCoverage.apply(r)
	s.log.Info("usage: summary read", "module", "usage", "attempts", count, "page_count", len(r.Attempts), "timezone", r.Timezone, "calendar_date", r.CalendarDate, "calendar_timezone", r.CalendarTimezone, "window_start", r.WindowStart, "window_end", r.WindowEnd, "window_hours", r.WindowEnd.Sub(r.WindowStart).Hours(), "provider_groups", len(r.Providers), "agent_groups", len(r.Agents), "session_groups", len(r.Sessions), "allowance_accounts", len(r.Allowances), "read_ms", time.Since(readStarted).Milliseconds())
	return captured, nil
}

var _ seam.UsageSummaryCapturer = (*Store)(nil)

func accumulate(t *seam.UsageTotals, v seam.UsageAttemptView) error {
	t.Attempts++
	accumulateTokenCoverage(&t.TokenCoverage, v)
	if v.EffectAt != nil && v.DispatchedAt == nil {
		t.UnmarkedCalls++
		t.Calls = nil
	} else if t.UnmarkedCalls == 0 {
		if t.Calls == nil {
			calls := 0
			t.Calls = &calls
		}
		if v.DispatchedAt != nil {
			*t.Calls = *t.Calls + 1
		}
	}
	if v.EffectAt != nil {
		t.EffectAttempts++
	}
	switch v.Coverage {
	case "complete":
		t.CompleteAttempts++
	case "partial", "estimated":
		t.PartialAttempts++
	default:
		t.UnobservedAttempts++
	}
	return addCounters(&t.Counters, v.Counters)
}
func bucketFor(v seam.UsageAttemptView) seam.UsageBucket {
	a := v.Attribution
	b := a.SelectedBinding
	return seam.UsageBucket{VendorID: a.Metadata.VendorID, AccountID: b.AccountID, AccountLabel: a.Metadata.AccountLabel, RouteInstanceID: b.RouteInstanceID, RouteGeneration: b.RouteGeneration, RouteTypeID: b.RouteTypeID, ModelBindingID: b.ModelBindingID, VendorModelID: b.VendorModelID, BillingLaneID: a.Metadata.BillingLaneID, IntendedClass: a.Metadata.IntendedClass, BillingEvidenceClass: "unavailable"}
}
