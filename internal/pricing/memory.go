package pricing

import (
	"errors"
	"sort"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Bounds, declared once (implementation directive rule 7). Published pricing
// is fetched at startup and held here; nothing is written to disk. Estimates
// are recomputable from usage and a snapshot, so the oldest are dropped, and
// the drop is logged.
const (
	maxSnapshotsPerVendor = 50
	maxEstimates          = 20000
)

// ErrNotRetained means the named snapshot or estimate is not in this
// process's memory (it ended with a restart, or was dropped at its bound).
var ErrNotRetained = errors.New("pricing: not retained in this process")

type estimateRecord struct {
	changed  uint64
	request  seam.PricingEstimateRequest
	result   seam.PricingEstimate
	key      string // measurement fingerprint, or the refresh-recalculation key
	original seam.OpaqueID
}

// memory is every pricing fact the process holds.
type memory struct {
	sourceChange map[string]uint64
	basis        uint64
	mu           sync.Mutex
	snapshots    map[string][]seam.PricingSnapshot // vendor -> newest first
	status       map[string]seam.PricingStatus     // vendor -> latest observation
	estimates    map[seam.OpaqueID]*estimateRecord
	order        []seam.OpaqueID
	byAttempt    map[seam.OpaqueID][]seam.OpaqueID
}

func newMemory() *memory {
	return &memory{sourceChange: map[string]uint64{}, snapshots: map[string][]seam.PricingSnapshot{}, status: map[string]seam.PricingStatus{},
		estimates: map[seam.OpaqueID]*estimateRecord{}, byAttempt: map[seam.OpaqueID][]seam.OpaqueID{}}
}

func (m *memory) addSnapshot(snapshot seam.PricingSnapshot, status seam.PricingStatus) (dropped int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := append([]seam.PricingSnapshot{snapshot}, m.snapshots[snapshot.VendorID]...)
	if len(list) > maxSnapshotsPerVendor {
		dropped = len(list) - maxSnapshotsPerVendor
		list = list[:maxSnapshotsPerVendor]
	}
	m.snapshots[snapshot.VendorID] = list
	m.status[snapshot.VendorID] = status
	m.basis++
	m.sourceChange[status.VendorID] = m.basis
	return dropped
}

func (m *memory) addFailure(status seam.PricingStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status[status.VendorID] = status
	m.basis++
	m.sourceChange[status.VendorID] = m.basis
}

func (m *memory) latestSnapshot(vendor string) *seam.PricingSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if list := m.snapshots[vendor]; len(list) > 0 {
		latest := list[0]
		return &latest
	}
	return nil
}

func (m *memory) snapshotByID(id seam.OpaqueID) (seam.PricingSnapshot, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, list := range m.snapshots {
		for _, snapshot := range list {
			if snapshot.SnapshotID == id {
				return snapshot, true
			}
		}
	}
	return seam.PricingSnapshot{}, false
}

// snapshotList is the vendor's snapshots in descending (observed, id) order.
func (m *memory) snapshotList(vendor string) []seam.PricingSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]seam.PricingSnapshot(nil), m.snapshots[vendor]...)
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].ObservedAt.Equal(out[j].ObservedAt) {
			return out[i].ObservedAt.After(out[j].ObservedAt)
		}
		return out[i].SnapshotID > out[j].SnapshotID
	})
	return out
}

func (m *memory) latestStatus(vendor string) (seam.PricingStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	status, ok := m.status[vendor]
	return status, ok
}

// addEstimate keeps the record and returns the IDs it dropped at the bound.
func (m *memory) addEstimate(rec *estimateRecord) (dropped []seam.OpaqueID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.estimates[rec.result.EstimateID] = rec
	if rec.original != "" {
		m.basis++
		rec.changed = m.basis
	}
	m.order = append(m.order, rec.result.EstimateID)
	m.byAttempt[rec.result.AttemptID] = append(m.byAttempt[rec.result.AttemptID], rec.result.EstimateID)
	for len(m.order) > maxEstimates {
		id := m.order[0]
		m.order = m.order[1:]
		if old, ok := m.estimates[id]; ok {
			attempt := old.result.AttemptID
			kept := m.byAttempt[attempt][:0]
			for _, other := range m.byAttempt[attempt] {
				if other != id {
					kept = append(kept, other)
				}
			}
			if len(kept) == 0 {
				delete(m.byAttempt, attempt)
			} else {
				m.byAttempt[attempt] = kept
			}
			delete(m.estimates, id)
		}
		dropped = append(dropped, id)
	}
	return dropped
}

func (m *memory) estimate(id seam.OpaqueID) (estimateRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.estimates[id]
	if !ok {
		return estimateRecord{}, false
	}
	return *rec, true
}

// forAttempt returns the attempt's estimates oldest first.
func (m *memory) forAttempt(attempt seam.OpaqueID) []estimateRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]estimateRecord, 0, len(m.byAttempt[attempt]))
	for _, id := range m.byAttempt[attempt] {
		out = append(out, *m.estimates[id])
	}
	return out
}

// A previously valued request can change when a source changes, its estimate
// is recalculated. Dropping a cached estimate does not publish a price.
func (s *Store) UsagePriceBasis() uint64 {
	s.mem.mu.Lock()
	defer s.mem.mu.Unlock()
	return s.mem.basis
}

// UsagePriceChanged excludes unrelated sources and recalculations. A
// recorded line needs neither lookup: its price is part of the evidence.
func (s *Store) UsagePriceChanged(since uint64, vendor string, id seam.OpaqueID) bool {
	source, _ := s.CompatSource(vendor)
	m := s.mem
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sourceChange[vendor] > since || m.sourceChange[source] > since {
		return true
	}
	for _, key := range m.byAttempt[id] {
		if m.estimates[key].changed > since {
			return true
		}
	}
	return false
}
