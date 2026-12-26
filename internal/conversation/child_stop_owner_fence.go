package conversation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type childStopAssignment struct {
	admission      seam.ChildAdmission
	state          string
	boot, archived bool
	interrupted    bool
}

// readChildStopAssignment reads one retained assignment for Stop. The job file
// is the saved record; the Store's projection only says whether the child
// predates this process (boot), which settlement uses.
func (s *Store) readChildStopAssignment(st *childState, origin seam.OpaqueID) (childStopAssignment, error) {
	var out childStopAssignment
	if err := checkPendingChildCaptureOrigin(st.root, origin); err != nil {
		return out, err
	}
	job, archived, err := s.homes.Jobs.ReadRetained(string(origin))
	if err != nil {
		return out, fmt.Errorf("read retained child assignment for Stop: %w", err)
	}
	var retained childOriginRecord
	if job.Kind != childJobKind || json.Unmarshal(job.Body, &retained) != nil || retained.Admission.WorkOriginID != origin || retained.Admission.ProducerRevision <= 0 {
		return out, admissionConflict("child_stop_assignment_unavailable", "The retained child assignment is unreadable or has a different identity.")
	}
	if err := checkPendingChildCaptureOrigin(st.root, origin); err != nil {
		return out, err
	}
	st.mu.Lock()
	_, inOrigins := st.origins[origin]
	_, boot := st.bootOrigins[origin]
	_, inLight := st.light[origin]
	if !inOrigins {
		boot = inLight
	}
	found := inOrigins || inLight
	if archived {
		_, found = st.recoveredOrigins[origin]
	}
	st.mu.Unlock()
	return childStopAssignment{admission: retained.Admission, state: job.State,
		interrupted: retained.RestartSettled != nil && job.State == jobfiles.StateInterrupted,
		boot:        boot || !found, archived: archived}, nil
}

// beginChildStopOperation holds placement stable for a retained Stop. Live
// cancellation uses the invocation's process-local owner instead.
func (s *Store) beginChildStopOperation(ctx context.Context, st *childState, origin seam.OpaqueID) (func(), error) {
	finishControl, err := beginPendingSensitiveChildControl(st.root, origin)
	if err != nil {
		return nil, err
	}
	finish, err := s.homes.Jobs.BeginOwnerOperation(ctx, string(origin))
	if err != nil {
		finishControl()
		return nil, err
	}
	return func() { defer finishControl(); finish() }, nil
}
