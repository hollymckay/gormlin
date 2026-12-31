package conversation

import (
	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// An exact historical read never registers the assignment with work, live
// controls, the pending delivery list or the restart settlement pass.
func (s *Store) coldChild(id seam.OpaqueID, includeArchive bool) (childOriginRecord, bool, error) {
	var job jobfiles.Job
	var err error
	if s == nil || s.homes == nil || s.homes.Jobs == nil {
		return childOriginRecord{}, false, admissionProtocol("child_state_unavailable", "The child assignment store is not available.")
	}
	if includeArchive {
		job, _, err = s.homes.Jobs.ReadRetainedKindExact(childJobKind, string(id))
	} else {
		job, err = s.homes.Jobs.Read(string(id))
	}
	if err == jobfiles.ErrRetainedEnvelopeMissing || (!includeArchive && jobfiles.IsMissing(err)) || (err == nil && job.Kind != childJobKind) {
		return childOriginRecord{}, false, nil
	}
	if err != nil {
		return childOriginRecord{}, false, err
	}
	rec, err := decodeChildAssignment(job)
	if err != nil {
		return childOriginRecord{}, false, err
	}
	rec.collapseResultRows()
	childLog(s).Debug("conversation.child.history_read", "module", "conversation", "child_origin_id", id, "state", job.State, "include_archive", includeArchive)
	return rec, true, nil
}

func (s *Store) historicalChildren(kind string, key seam.OpaqueID) ([]childOriginRecord, error) {
	ids, err := s.childPointers(kind, key)
	if err != nil {
		return nil, err
	}
	var records []childOriginRecord
	for _, id := range ids {
		rec, found, err := s.coldChild(id, kind == "legacy_command")
		if err != nil {
			return nil, err
		}
		if found {
			records = append(records, rec)
		}
	}
	return records, nil
}

func (s *Store) coldResult(id seam.OpaqueID) (childOriginRecord, seam.ChildResultObservation, bool, error) {
	records, err := s.historicalChildren("result", id)
	for _, rec := range records {
		for _, obs := range rec.Results {
			if obs.ResultID == id && obs.ChildWorkOriginID == rec.Admission.WorkOriginID {
				return rec, resultHeader(obs), true, nil
			}
		}
	}
	return childOriginRecord{}, seam.ChildResultObservation{}, false, err
}

func (s *Store) childResultHeader(st *childState, id seam.OpaqueID) (childOriginRecord, seam.ChildResultObservation, bool, error) {
	st.mu.Lock()
	obs, ok := st.results[id]
	rec, known := st.origins[obs.ChildWorkOriginID]
	if !known {
		rec, known = st.recoveredOrigins[obs.ChildWorkOriginID]
	}
	st.mu.Unlock()
	if !ok || !known {
		return s.coldResult(id)
	}

	return rec, obs, true, nil
}

func (s *Store) childChatAdmissions(chat seam.OpaqueID) ([]seam.ChildAdmission, error) {
	records, err := s.historicalChildren("chat", chat)
	if err != nil {
		return nil, err
	}
	var out []seam.ChildAdmission
	for _, rec := range records {
		if rec.Admission.Child.ConversationID == chat {
			out = append(out, rec.Admission)
		}
	}
	return out, nil
}

// Read-only callers may still need a historical selection or target. The
// dispatch path deliberately continues to require a live registered origin.
func (s *Store) workOriginForRead(origin seam.OpaqueID) (dispatchOrigin, error) {
	current, err := loadWorkOrigin(origin)
	if err == nil {
		return current, nil
	}
	rec, found, readErr := s.coldChild(origin, false)
	if readErr != nil {
		return dispatchOrigin{}, readErr
	}
	if !found {
		return dispatchOrigin{}, err
	}
	a := rec.Admission
	return dispatchOrigin{kind: "child", operationID: a.OperationID, target: a.Child, binding: a.Binding, routeModel: a.RouteModel, traceID: a.TraceID, parentUnitID: a.ParentUnitID}, nil
}
