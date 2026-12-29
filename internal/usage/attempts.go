package usage

import (
	"context"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// AttemptsByID reads the already-normalized per-attempt accounting projection.
// Unrequested and unresolved IDs are absent. A failed line is logged by ID;
// goalruntime.makeAccounting marks just that membership unavailable.
func (s *Store) AttemptsByID(ctx context.Context, ids []seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := s.attempts
	b.mu.RLock()
	refs := b.references(ids)
	b.mu.RUnlock()
	rows, _, err := b.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	return views(rows), ctx.Err()
}
func (b *book) references(ids []seam.OpaqueID) []reference {
	seen := make(map[seam.OpaqueID]bool, len(ids))
	refs := make([]reference, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		r := b.ref(id)
		if r.disk != nil || r.live != nil {
			refs = append(refs, r)
		}
	}
	return refs
}

// AttemptsByOperation returns every attempt this process holds for exactly one
// operation, ordered by attempt id.
func (s *Store) AttemptsByOperation(ctx context.Context, operation seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	if operation == "" {
		return nil, fmt.Errorf("usage: exact operation id required")
	}
	b := s.attempts
	b.mu.RLock()
	refs := b.references(b.byOperation[operation])
	b.mu.RUnlock()
	rows, _, err := b.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	result := views(rows)
	if len(result) > 1 {
		sort.Slice(result, func(i, j int) bool { return result[i].Attribution.AttemptID < result[j].Attribution.AttemptID })
	}
	return result, nil
}
