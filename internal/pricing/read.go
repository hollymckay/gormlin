package pricing

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (s *Store) Status(ctx context.Context) (seam.PricingStatusReply, error) {
	reply := seam.PricingStatusReply{ObservedAt: time.Now().UTC(), Sources: make([]seam.PricingStatus, 0, 4)}
	for _, vendor := range pricingVendors {
		source, _ := s.source(vendor)
		status := seam.PricingStatus{VendorID: vendor, SourceURL: source, State: "not_observed"}
		if observed, ok := s.mem.latestStatus(vendor); ok {
			status = observed
		}
		if latest := s.mem.latestSnapshot(vendor); latest != nil {
			status.LastSuccessAt = &latest.ObservedAt
			if status.SnapshotID == "" {
				status.SnapshotID = latest.SnapshotID
				status.ContentSHA256 = latest.ContentSHA256
				status.ParserVersion = latest.ParserVersion
				status.EffectiveDate = latest.EffectiveDate
			}
		}
		reply.Sources = append(reply.Sources, status)
	}
	return reply, nil
}

func (s *Store) Snapshot(ctx context.Context, id seam.OpaqueID) (seam.PricingSnapshot, error) {
	snapshot, ok := s.mem.snapshotByID(id)
	if !ok {
		return seam.PricingSnapshot{}, fmt.Errorf("%w: snapshot %s", ErrNotRetained, id)
	}
	return snapshot, nil
}

func (s *Store) Snapshots(ctx context.Context, vendor string, limit int) (seam.PricingSnapshotList, error) {
	if _, ok := s.source(vendor); !ok {
		return seam.PricingSnapshotList{}, fmt.Errorf("pricing: unsupported vendor")
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	list := s.mem.snapshotList(vendor)
	if len(list) > limit {
		list = list[:limit]
	}
	return seam.PricingSnapshotList{VendorID: vendor, Snapshots: list}, nil
}

func (s *Store) latestSnapshot(ctx context.Context, vendor string) (*seam.PricingSnapshot, error) {
	return s.mem.latestSnapshot(vendor), nil
}
