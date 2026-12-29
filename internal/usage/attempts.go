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
	refs := s.attempts.find(ids, false)
	rows, _, err := s.attempts.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	return views(rows), ctx.Err()
}

// AttemptsByOperation returns every attempt this process holds for exactly one
// operation, ordered by attempt id.
func (s *Store) AttemptsByOperation(ctx context.Context, operation seam.OpaqueID) ([]seam.UsageAttemptView, error) {
	if operation == "" {
		return nil, fmt.Errorf("usage: exact operation id required")
	}
	refs := s.attempts.find([]seam.OpaqueID{operation}, true)
	rows, _, err := s.attempts.readBatch(ctx, refs)
	if err != nil {
		return nil, err
	}
	result := views(rows)
	if len(result) > 1 {
		sort.Slice(result, func(i, j int) bool { return result[i].Attribution.AttemptID < result[j].Attribution.AttemptID })
	}
	return result, nil
}

// One scan for a batch of operations. A single attempt uses binary search
// within each frozen segment; the full ID is always checked after ReadAt.
func (b *book) find(ids []seam.OpaqueID, operation bool) []reference {
	b.rollDay()
	b.mu.RLock()
	defer b.mu.RUnlock()
	seen := map[seam.OpaqueID]bool{}
	var refs []reference
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if operation {
			for _, a := range b.byOperation[id] {
				refs = append(refs, reference{live: b.attempts[a]})
			}
		} else if st := b.attempts[id]; st != nil {
			refs = append(refs, reference{live: st})
			continue
		}
		h := idHash(id)
		for k, rows := range b.history {
			if !operation {
				i := sort.Search(len(rows), func(i int) bool { return rows[i].attempt >= h })
				rows = rows[i:]
			}
			for _, r := range rows {
				if !operation && r.attempt != h {
					break
				}
				if operation && r.operation != h {
					continue
				}
				e := k.entry(r)
				refs = append(refs, reference{disk: &e, want: id, operation: operation})
			}
		}
	}
	return refs
}
