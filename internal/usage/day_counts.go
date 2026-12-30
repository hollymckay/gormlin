package usage

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type rateKey struct {
	account, route seam.OpaqueID
	model          string
}
type sample struct {
	id   seam.OpaqueID
	at   int64
	rate float64
}

func (b *book) indexLimits(e *entry, a seam.UsageAttribution) {
	model := requestModel(a)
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
	recent[i] = sample{e.ID, at, e.Rate}
	b.samples[k] = recent
}
