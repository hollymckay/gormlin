package goals

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// TryBeginChildJobObservation never waits in an owner callback. A concurrent
// observation is coalesced only after its exact outcome and wake disposition
// have already been retained; background recovery owns any remaining wake.
func (s *Store) TryBeginChildJobObservation(ctx context.Context, target seam.JobTarget, state string) (finish func(), coalesced bool, err error) {
	if target.JobID == "" || target.JobAttemptID == "" {
		return nil, false, fmt.Errorf("goal child wake requires an exact job attempt")
	}
	files, err := s.jobs()
	if err != nil || files == nil {
		return nil, false, fmt.Errorf("goal child wake jobs authority unavailable: %v", err)
	}
	key, err := json.Marshal([2]seam.OpaqueID{target.JobID, target.JobAttemptID})
	if err != nil {
		return nil, false, err
	}
	release, acquired, err := files.TryAcquireActionReplayKey(ctx, "\x00goal-child-wake", string(key))
	if err != nil {
		return nil, false, err
	}
	if !acquired {
		id, err := s.childOwner(ctx, target.JobID)
		if err != nil {
			return nil, false, fmt.Errorf("coalesce goal child observation: %w", err)
		}
		found := false
		if id != "" {
			job, err := s.readJob(id)
			if err != nil {
				return nil, false, err
			}
			g, err := s.hist.selected(ctx, job, "children")
			if err != nil {
				return nil, false, fmt.Errorf("coalesce goal child observation %s: %w", job.ID, err)
			}
			for _, c := range g.body.Children {
				if c.WorkOriginID != target.JobID {
					continue
				}
				if found || c.Kind != childKindJob || c.JobAttemptID != target.JobAttemptID || c.State != state || c.ObservedAt.IsZero() || c.JobWake == nil || c.JobWake.GoalRevision == 0 {
					return nil, false, fmt.Errorf("goal child observation is busy and its exact outcome is not yet safely retained")
				}
				switch c.JobWake.State {
				case "pending", "started", "finished", "not_required":
				default:
					return nil, false, fmt.Errorf("goal child observation is busy with unknown wake disposition")
				}
				found = true
			}
		}
		if !found {
			return nil, false, fmt.Errorf("goal child observation is busy before its exact outcome was retained; retry it")
		}
		return nil, true, nil
	}
	end, err := files.BeginOwnerOperation(ctx, string(target.JobID))
	if err != nil {
		release()
		return nil, false, err
	}
	return func() { end(); release() }, false, nil
}
