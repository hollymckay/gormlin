package usage

import (
	"sort"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Full UTC days need just two counts. Only the two partial days of an
// arbitrary rule window need individual admission times. Preserve both
// legacy binding scope and route/model identity for overlapping rules.
type dayLane struct {
	day   time.Time
	scope seam.RequestLimitScope
	model string
	mode  seam.ExecutionMode
}
type dayCount struct {
	entries []*entry
	effects int64
}
type rateKey struct {
	account, route seam.OpaqueID
	model          string
}
type sample struct {
	at   int64
	rate float64
}

func (b *book) indexLimits(e *entry, a seam.UsageAttribution) {
	model := requestModel(a)
	mode := a.SelectedBinding.ExecutionMode
	if a.SelectedRouteModel != nil {
		mode = a.SelectedRouteModel.ExecutionMode
	}
	key := dayLane{e.Admitted.UTC().Truncate(24 * time.Hour), policyScope(a), model, mode}
	d := b.days[key]
	if d == nil {
		d = &dayCount{}
		b.days[key] = d
	}
	d.entries = append(d.entries, e)
	if e.Effect {
		d.effects++
	}
	k := rateKey{a.SelectedBinding.AccountID, a.SelectedBinding.RouteInstanceID, model}
	if old := b.destinations[k]; e.lane.Destination != "" && (old == nil || e.newer(old)) {
		b.destinations[k] = e
	}
	if e.Rate <= 0 {
		return
	}
	recent := b.samples[k]
	at := e.Dispatch.UnixNano()
	i := sort.Search(len(recent), func(i int) bool { return recent[i].at < at })
	if i >= rateSamples {
		return
	}
	if len(recent) < rateSamples {
		recent = append(recent, sample{})
	}
	copy(recent[i+1:], recent[i:])
	recent[i] = sample{at, e.Rate}
	b.samples[k] = recent
}
