package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A completed result whose source operation started a context rollover is a
// handoff closeout, not the work origin's result. Rollover intents that have
// not committed end with the process, so the fact is written onto the retained
// result itself (CloseoutRolloverCommandID in the child's job file), both when
// the rollover starts after the result and when the result is captured after
// the rollover started. A later result of the same origin supersedes the
// closeout by its own source, so the field never needs clearing.

// closeoutRolloverFor names the rollover started from the result's source
// operation, when the result is a completed closeout. It reads the links the
// hub holds and never fails; the error is kept for its callers.
func closeoutRolloverFor(_ context.Context, obs seam.ChildResultObservation) (seam.OpaqueID, error) {
	if obs.Outcome != seam.OutcomeCompleted {
		return "", nil
	}
	view, found := rolloverFromSource(obs.Source.OperationID)
	if !found {
		return "", nil
	}
	return view.CommandID, nil
}

// qualifyCapturedCloseout stamps a replayed result with the rollover its
// source operation started, when it has none yet. The caller holds
// childCloseoutMu, as for a newly captured observation.
func (s *Store) qualifyCapturedCloseout(ctx context.Context, st *childState, obs seam.ChildResultObservation) (seam.ChildResultObservation, error) {
	command, err := closeoutRolloverFor(ctx, obs)
	if err != nil || command == "" || command == obs.CloseoutRolloverCommandID {
		return obs, err
	}
	marker, err := s.persistCloseoutMarker(ctx, obs, command)
	if err != nil {
		return seam.ChildResultObservation{}, fmt.Errorf("save child result %s closeout: %w", obs.ResultID, err)
	}
	if marker == "" {
		// The result is in memory and the retained record does not hold it:
		// save it with its marker rather than leave an unstamped copy behind.
		marker, err = s.saveUnsavedCloseout(ctx, obs, command)
		if err != nil {
			return seam.ChildResultObservation{}, fmt.Errorf("save child result %s closeout: %w", obs.ResultID, err)
		}
	}
	if marker == "" {
		return obs, nil
	}
	// Stamping a marker changes no bytes of the run, so an earlier process's
	// result keeps its backing snapshot: the marker goes onto the projection
	// and the whole run is still read from the retained job when a reader asks
	// for it. The answer below is the full observation, never the projection.
	st.mu.Lock()
	current, found := st.results[obs.ResultID]
	if !found {
		// The store no longer holds the result; the replay's whole
		// observation is all this process has, stamped with the saved marker.
		st.mu.Unlock()
		obs.CloseoutRolloverCommandID = marker
		s.log.Info("conversation.child.closeout_projection_absent", "module", "conversation", "result_id", obs.ResultID,
			"child_origin_id", obs.ChildWorkOriginID, "command_id", marker)
		return obs, nil
	}
	current.CloseoutRolloverCommandID = marker
	st.results[obs.ResultID] = current
	v := st.snapshotLocked(current)
	st.mu.Unlock()
	filled, fullErr := v.full()
	if fullErr != nil {
		return seam.ChildResultObservation{}, fmt.Errorf("read child result %s closeout: %w", obs.ResultID, fullErr)
	}
	s.log.Info("conversation.child.closeout_projection_kept", "module", "conversation", "result_id", obs.ResultID,
		"child_origin_id", obs.ChildWorkOriginID, "command_id", marker, "backing_kept", v.backing != nil)
	return filled, nil
}

// markCloseoutRollover stamps the already captured completed results of the
// operation a rollover started from.
// The caller holds childCloseoutMu. Each retained marker is committed before
// its process projection changes; a marker already saved stands on a retry.
func (s *Store) markCloseoutRollover(ctx context.Context, operation, command seam.OpaqueID) error {
	if operation == "" {
		return nil
	}
	st, err := s.children()
	if err != nil {
		return err
	}
	// Captures reserve under childCloseoutMu before their durable replacement.
	// A released-but-unconfirmed attempt must not become rollover evidence just
	// because its bytes happen to be visible to the retained scan.
	if err = checkPendingChildCaptureOperation(st.root, operation); err != nil {
		return err
	}
	marked, err := s.retainedCloseoutResults(ctx, operation)
	if err != nil {
		return err
	}
	sort.Slice(marked, func(i, j int) bool {
		if marked[i].ChildWorkOriginID != marked[j].ChildWorkOriginID {
			return marked[i].ChildWorkOriginID < marked[j].ChildWorkOriginID
		}
		return marked[i].ResultID < marked[j].ResultID
	})
	// A completed result of the operation that only this process holds (its job
	// file write has not landed) is saved now, with its marker, so a later
	// retry cannot write it unstamped.
	saved := make(map[seam.OpaqueID]bool, len(marked))
	for _, r := range marked {
		saved[r.ResultID] = true
	}
	// Each unsaved result is captured with its backing under the lock and read
	// whole off it before the write: an earlier process's row is saved with
	// the run the retained snapshot still holds, not with an empty Response.
	var unsaved []childResultSnapshot
	st.mu.Lock()
	for _, r := range st.results {
		if r.Source.OperationID == operation && r.Outcome == seam.OutcomeCompleted && !saved[r.ResultID] {
			unsaved = append(unsaved, st.snapshotLocked(r))
		}
	}
	st.mu.Unlock()
	sort.Slice(unsaved, func(i, j int) bool { return unsaved[i].obs.ResultID < unsaved[j].obs.ResultID })
	for _, v := range unsaved {
		if err = ctx.Err(); err != nil {
			return err
		}
		r, fullErr := v.full()
		if fullErr != nil {
			return fmt.Errorf("read child result %s closeout: %w", v.obs.ResultID, fullErr)
		}
		marker, saveErr := s.saveUnsavedCloseout(ctx, r, command)
		if saveErr != nil {
			return fmt.Errorf("save child result %s closeout: %w", r.ResultID, saveErr)
		}
		if marker == "" {
			continue
		}
		st.mu.Lock()
		if current, exists := st.results[r.ResultID]; exists {
			current.CloseoutRolloverCommandID = marker
			st.results[r.ResultID] = current
		}
		st.mu.Unlock()
		s.log.Info("conversation.child.closeout_marked", "module", "conversation", "result_id", r.ResultID, "child_origin_id", r.ChildWorkOriginID,
			"operation_id", operation, "command_id", marker, "saved_with_marker", true)
	}
	var finish []func()
	defer func() {
		for i := len(finish) - 1; i >= 0; i-- {
			finish[i]()
		}
	}()
	owners := make(map[seam.OpaqueID]bool)
	for _, r := range marked {
		if owners[r.ChildWorkOriginID] {
			continue
		}
		done, beginErr := s.homes.Jobs.BeginOwnerOperation(ctx, string(r.ChildWorkOriginID))
		if beginErr != nil {
			return beginErr
		}
		owners[r.ChildWorkOriginID] = true
		finish = append(finish, done)
	}
	for _, r := range marked {
		if err = ctx.Err(); err != nil {
			return err
		}
		marker, err := s.persistCloseoutMarker(ctx, r, command)
		if err != nil {
			return fmt.Errorf("save child result %s closeout: %w", r.ResultID, err)
		}
		if marker == "" {
			continue
		}
		st.mu.Lock()
		current, exists := st.results[r.ResultID]
		if exists {
			current.CloseoutRolloverCommandID = marker
			st.results[r.ResultID] = current
		}
		st.mu.Unlock()
		s.log.Info("conversation.child.closeout_marked", "module", "conversation", "result_id", r.ResultID, "child_origin_id", r.ChildWorkOriginID,
			"operation_id", operation, "command_id", marker)
	}
	return nil
}

// saveUnsavedCloseout writes a result the retained record does not hold, with
// the rollover it closed out, and returns the marker the file then holds. An
// archived child takes no records and a child with no job file has no record to
// write into, so those have nothing to close.
func (s *Store) saveUnsavedCloseout(ctx context.Context, obs seam.ChildResultObservation, command seam.OpaqueID) (seam.OpaqueID, error) {
	obs.CloseoutRolloverCommandID = command
	if _, err := s.persistChildResult(ctx, obs); err != nil {
		if errors.Is(err, errChildJobArchived) || errors.Is(err, errChildAssignmentMissing) {
			return "", nil
		}
		return "", err
	}
	return s.persistCloseoutMarker(ctx, obs, command)
}

// persistCloseoutMarker records command as the rollover the result closed out,
// in the retained child job file. It returns the marker the file now holds;
// an empty marker means the file no longer holds the result, which has nothing
// to close out. A marker already saved stands: the saved copy is what a reload
// reads.
func (s *Store) persistCloseoutMarker(ctx context.Context, obs seam.ChildResultObservation, command seam.OpaqueID) (seam.OpaqueID, error) {
	ctx, flush := stateNotificationScope(ctx)
	defer flush()
	childJobMu.Lock()
	var notify func()
	defer func() {
		childJobMu.Unlock()
		if notify != nil {
			finishAfterStateNotifications(ctx, notify)
		}
	}()
	job, _, err := s.homes.Jobs.ReadRetained(string(obs.ChildWorkOriginID))
	if err != nil {
		return "", err
	}
	var rec childOriginRecord
	if err = json.Unmarshal(job.Body, &rec); err != nil {
		return "", err
	}
	// A result written twice is stamped and stored as one row.
	rec.collapseResultRows()
	for i := range rec.Results {
		r := &rec.Results[i]
		if r.ResultID != obs.ResultID {
			continue
		}
		if r.CloseoutRolloverCommandID != "" {
			return r.CloseoutRolloverCommandID, nil
		}
		r.CloseoutRolloverCommandID = command
		if job.Body, err = json.Marshal(rec); err != nil {
			return "", err
		}
		return command, s.homes.Jobs.WriteDeferred(job, &notify)
	}
	return "", nil
}

// ChildResultCloseoutRollover reads the rollover a retained result closed out,
// from the result in the child's job file. Results written before the field
// existed carry none and read as an ordinary result.
func (s *Store) ChildResultCloseoutRollover(resultID seam.OpaqueID) (seam.OpaqueID, bool) {
	st, err := s.children()
	if err != nil {
		return "", false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.results[resultID]
	return r.CloseoutRolloverCommandID, ok && r.CloseoutRolloverCommandID != ""
}
