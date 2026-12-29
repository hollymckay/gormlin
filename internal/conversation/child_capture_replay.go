package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// replayCapturedChildResult answers a capture whose source (kind and receipt)
// already has a result with that saved result. The retry is not compared
// with it: the saved result is the answer.
func (s *Store) replayCapturedChildResult(ctx context.Context, st *childState, command seam.ChildResultCaptureCommand) (seam.ChildResultObservation, bool, error) {
	if err := s.lockChildCloseout(ctx, "capture_replay", "child_origin_id", safeLogID(command.ChildWorkOriginID), "command_id", safeLogID(command.CommandID)); err != nil {
		return seam.ChildResultObservation{}, false, err
	}
	defer childCloseoutMu.Unlock()
	saved, found := st.resultForSource(command.ChildWorkOriginID, command.Source)
	if !found {
		return seam.ChildResultObservation{}, false, nil
	}
	obs, err := saved.full(s)
	if err != nil {
		// The replay answer is the whole saved result; a backing that cannot
		// yield it is reported rather than settled from a partial row.
		return seam.ChildResultObservation{}, true, err
	}
	current, err := s.qualifyCapturedCloseout(ctx, st, obs)
	if err == nil {
		err = s.checkCapturedResultSettlement(current)
	}
	return current, true, err
}
