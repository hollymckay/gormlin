package conversation

import (
	"errors"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Adopting a slimmed child job into the in-process books: the file is cut first,
// then each landed cut is carried over only where the row still holds the run
// that was verified.

// adoptSlimmed brings the in-process books to what the file now holds: only
// the cuts this attempt landed, and only a row still holding the verified run.
// A row whose backing no longer decodes or holds that run is an explicit
// error, never a silently stale row.
func (s *Store) adoptSlimmed(st *childState, origin seam.OpaqueID, landed map[seam.OpaqueID]seam.ChildResultObservation, verified map[seam.OpaqueID]string, kept *childInputKept) error {
	var errs []error
	for id, cut := range landed {
		if err := s.adoptCutResult(st, id, cut, verified[id]); err != nil {
			errs = append(errs, err)
		}
	}
	st.mu.Lock()
	if kept != nil {
		if rec, ok := st.origins[origin]; ok && rec.InputKept == nil {
			rec.Command.Input, rec.InputKept = childInputStub(*kept), kept
			st.origins[origin] = rec
		}
	}
	st.mu.Unlock()
	return errors.Join(errs...)
}

// adoptCutResult replaces one in-process result's run with the cut the file now
// holds. An earlier process's row is its observation plus a job snapshot, so
// its run is read back outside st.mu and compared with the exact run that was
// verified. A newer replacement (another st.runs entry, another Response
// pointer) is left untouched, and only the two cut fields move: the row's own
// closeout marker stays.
func (s *Store) adoptCutResult(st *childState, id seam.OpaqueID, cut seam.ChildResultObservation, verified string) error {
	st.mu.Lock()
	cur, ok := st.results[id]
	v := st.snapshotLocked(cur)
	st.mu.Unlock()
	if !ok {
		return nil
	}
	full, err := v.full()
	if err != nil {
		return fmt.Errorf("result %s: %w", id, err)
	}
	if responseJSON(full) != verified {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if cur, ok := st.results[id]; ok && cur.ResponseKept == nil && sameRun(cur, v.obs) &&
		st.runs[id] == v.backing && cur.Response == v.obs.Response {
		next := cur
		next.Response, next.ResponseKept = cut.Response, cut.ResponseKept
		st.setResultLocked(next)
	}
	return nil
}
