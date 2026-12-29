package usage

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usagevaluation"
)

// A session token total alone cannot be priced. Keep the independent counters,
// tier, band evidence and measurement identity used by usagevaluation.requestFor
// and measurementFingerprint. The same evaluator still decides which recorded
// prices apply and which measurements need pricing. Image charges need the
// provider facts on the line, which never go into the index.
type moneyDelta struct {
	Counters                              seam.UsageCounters
	Recorded                              *seam.UsageRecordedCost `json:",omitempty"`
	Host                                  *seam.UsageHostEstimate `json:",omitempty"`
	Effect, Observed                      *time.Time              `json:",omitempty"`
	Coverage, Reason, Source, Class, Tier string                  `json:",omitempty"`
	WindowID                              seam.OpaqueID           `json:",omitempty"`
	Thread                                bool                    `json:",omitempty"`
	Last                                  *seam.UsageCounters     `json:",omitempty"`
}

func priceInputs(v seam.UsageAttemptView) *moneyDelta {
	if usagevaluation.GeneratedImages(v.LastObservation) != nil {
		return nil
	}
	d := &moneyDelta{Counters: v.Counters, Recorded: v.RecordedCost, Host: v.HostEstimate, Effect: v.EffectAt, Observed: v.LastObservedAt, Coverage: v.Coverage, Reason: v.Reason, Source: v.LastSource, Class: v.UsageEvidenceClass}
	if w := v.Attribution.ModelWindow; w != nil && v.Attribution.SelectedRouteModel == nil {
		d.WindowID = w.ObservationID
	}
	if o := v.LastObservation; o != nil {
		d.Tier = o.ObservedServiceTier
		if o.Scope == "thread_cumulative" {
			d.Thread = true
			d.Last = o.Last
		}
	}
	return d
}
func (e *entry) priceView() seam.UsageAttemptView {
	d := e.Budget.Money
	v := seam.UsageAttemptView{Attribution: e.attribution(), Counters: d.Counters, RecordedCost: d.Recorded, HostEstimate: d.Host, EffectAt: d.Effect, DispatchedAt: e.Dispatch, FinishedAt: &e.Finished, Outcome: e.lane.Outcome, ObservedDestination: e.lane.Destination, Coverage: d.Coverage, Reason: d.Reason, LastObservedAt: d.Observed, LastSource: d.Source, UsageEvidenceClass: d.Class}
	if d.WindowID != "" {
		v.Attribution.ModelWindow = &seam.UsageModelWindow{ObservationID: d.WindowID}
	}
	if d.Observed != nil {
		v.EvidenceCount = 1
		v.FirstEvidenceID, v.LatestEvidenceID, v.LastObservationID = e.ID, e.ID, e.ID
		v.LastObservation = &seam.UsageObservation{ObservedServiceTier: d.Tier}
		if d.Thread {
			v.LastObservation.Scope = "thread_cumulative"
			v.LastObservation.Last = d.Last
		}
	}
	if e.local != nil {
		e.local.apply(&v)
	}
	if e.late != nil {
		e.late.apply(&v)
	}
	return v
}

// Preserve positions even for gaps: the policy bound applies to candidates,
// not successful reads, and the requalification snapshot includes them all.
func (b *book) priceViews(ctx context.Context, refs []reference) ([]seam.UsageAttemptView, error) {
	out := make([]seam.UsageAttemptView, len(refs))
	var need []reference
	var positions map[seam.OpaqueID]int
	for i, r := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch {
		case r.live != nil:
			out[i] = r.live.view
		case r.disk.Budget.Money != nil:
			out[i] = r.disk.priceView()
		default:
			if positions == nil {
				positions = map[seam.OpaqueID]int{}
			}
			positions[r.disk.ID] = i
			need = append(need, r)
		}
	}
	if len(need) > 0 {
		rows, _, err := b.frozenRows(ctx, need)
		if err != nil {
			return nil, err
		}
		for _, st := range rows {
			out[positions[st.view.Attribution.AttemptID]] = st.view
		}
	}
	return out, nil
}

// CapturePlanCredit returns frozen pricing inputs only, never a detail page.
func (s *Store) CapturePlanCredit(ctx context.Context, q seam.UsageSummaryRequest) ([]seam.UsageAttemptView, int, error) {
	w, err := resolveCalendar(q, time.Now(), time.Local)
	if err != nil {
		return nil, 0, err
	}
	refs := s.windowRefs(q.Filter, w.start, w.end)
	rows, err := s.attempts.priceViews(ctx, refs)
	if err != nil {
		return nil, 0, err
	}
	n := 0
	for i := range rows {
		if rows[i].Attribution.AttemptID == "" && refs[i].disk != nil {
			continue
		}
		if n != i {
			rows[n] = rows[i]
		}
		n++
	}
	return rows[:n], len(rows) - n, ctx.Err()
}
