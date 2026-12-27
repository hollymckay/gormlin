package jobfiles

import "iter"

// ListEach returns every active job of kind ("" for all kinds), oldest first,
// one row at a time and each with its own copy of Body. It is List without the
// whole-list body copy: the sorted slice is held while the caller ranges and
// each row is detached with cloneJob only when it is yielded, so a caller that
// stops early (yield returns false) pays for no body beyond the rows it read.
// The index never changes a Body in place (a write replaces the whole entry),
// so the copies stay detached after mu is released. The caller must not retain
// a yielded Body as a handle on the index; it owns that copy.
func (s *Store) ListEach(kind string) (iter.Seq[Job], error) {
	jobs, err := s.listShared(kind)
	if err != nil {
		return nil, err
	}
	return func(yield func(Job) bool) {
		for _, job := range jobs {
			if !yield(cloneJob(job)) {
				return
			}
		}
	}, nil
}
