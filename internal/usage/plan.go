package usage

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Each account has one billing period. The historical part stays fixed
// between midnight, a delayed write and a price change. Keep the model sums
// separate so mixed currencies are still handled by finishUsageTotal.
type priorPlan struct {
	start  time.Time
	n      int
	basis  uint64
	models []seam.UsageModelValuation
}

func (s *Store) CapturePlanCredit(ctx context.Context, q seam.UsageSummaryRequest, v seam.UsageValuator, value func(context.Context, seam.UsageValuator, []seam.UsageAttemptView) (*seam.UsageWindowValuation, string)) ([]seam.UsageModelValuation, int, int, string) {
	w, err := resolveCalendar(q, time.Now(), time.Local)
	if err != nil {
		return nil, 0, 0, "period_usage_unavailable"
	}
	id := q.Filter.AccountID
	refs := s.windowRefs(q.Filter, w.start, w.end)
	live, old := splitRefs(refs)
	var basis uint64
	var ok bool
	if p, has := v.(interface{ UsagePriceBasis() (uint64, bool) }); has {
		basis, ok = p.UsagePriceBasis()
	}
	s.sumsMu.Lock()
	p := s.plans[id]
	s.sumsMu.Unlock()
	missing := 0
	sum := func(part []reference) ([]seam.UsageModelValuation, string) {
		if len(part) == 0 {
			return nil, ""
		}
		rows, gaps, err := s.attempts.frozenRows(ctx, part)
		if err != nil {
			return nil, "period_usage_unavailable"
		}
		missing += len(gaps)
		sortStates(rows)
		window, reason := value(ctx, v, views(rows))
		if window == nil {
			return nil, reason
		}
		return window.Models, ""
	}
	if !ok || p.n != len(old) || p.start != w.start || p.basis != basis {
		models, why := sum(old)
		if why != "" {
			return nil, len(refs), missing, why
		}
		p = priorPlan{w.start, len(old), basis, models}
		if ok && missing == 0 {
			s.sumsMu.Lock()
			if s.plans == nil {
				s.plans = map[seam.OpaqueID]priorPlan{}
			}
			s.plans[id] = p
			s.sumsMu.Unlock()
		}
	}
	now, why := sum(live)
	return append(now, p.models...), len(refs), missing, why
}
