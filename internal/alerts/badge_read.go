package alerts

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/statewatch"
)

// Subscribe is the authority's one change notification: a signal raised
// whenever the alert view may have changed (Store.Subscribe).
func (a *Authority) Subscribe() *statewatch.Signal {
	if a == nil || a.store == nil {
		return statewatch.NewSignal()
	}
	return a.store.Subscribe()
}

// ReadBadge is the badge Read reports, read without the per-target ceiling
// rows only the Alerts page shows. It also returns the next moment a ceiling
// period starts or ends, when the badge can change with nothing written; the
// zero time when no ceiling period is ahead.
func (a *Authority) ReadBadge(ctx context.Context) (seam.AlertBadgeObservation, time.Time, error) {
	if a == nil || a.store == nil || a.config == nil {
		return seam.AlertBadgeObservation{}, time.Time{}, fmt.Errorf("alerts: host authority unavailable")
	}
	view, err := a.config.ReadConfig(ctx)
	if err != nil {
		return seam.AlertBadgeObservation{}, time.Time{}, err
	}
	projection, err := a.store.readProjection(ctx, a.store.liveRuns(""))
	if err != nil {
		return seam.AlertBadgeObservation{}, time.Time{}, err
	}
	badge := a.currentCeilingBadge(ctx, view, projection.Preferences, projection.Badge)
	return badge, nextCeilingBoundary(view, time.Now().UTC()), nil
}

// nextCeilingBoundary is the earliest moment after now at which an enabled
// ceiling's window opens or closes or its day, week or month period starts
// again: the count it measures restarts there.
func nextCeilingBoundary(view seam.ConfigView, now time.Time) time.Time {
	var next time.Time
	consider := func(enabled bool, inactive, period string, start, end time.Time) {
		if !enabled || inactive != "" || start.IsZero() || end.IsZero() || !start.Before(end) {
			return
		}
		at := start
		if !now.Before(start) {
			if !now.Before(end) {
				return
			}
			_, at = seam.CeilingPeriodAt(period, start, end, now)
			if at.After(end) {
				at = end
			}
		}
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	for _, rule := range view.Rules {
		consider(rule.Enabled, rule.InactiveReason, rule.Period, rule.WindowStart, rule.WindowEnd)
	}
	for _, rule := range view.TimeRules {
		consider(rule.Enabled, rule.InactiveReason, rule.Period, rule.WindowStart, rule.WindowEnd)
	}
	for _, rule := range view.MoneyRules {
		consider(rule.Enabled, rule.InactiveReason, rule.Period, rule.WindowStart, rule.WindowEnd)
	}
	return next
}
