package conversation

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// childResultsOf lists the captured results of one child origin, oldest first.
// A completed assignment need not be in the recovery book.
func (s *Store) childResultsOf(origin seam.OpaqueID) ([]seam.ChildResultObservation, error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return nil, err
	}
	if err = checkPendingChildCaptureOrigin(root, origin); err != nil {
		return nil, err
	}
	st, err := s.children()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	var out []seam.ChildResultObservation
	for _, obs := range st.results {
		if obs.ChildWorkOriginID == origin {
			out = append(out, obs)
		}
	}
	_, live := st.origins[origin]
	_, recovered := st.recoveredOrigins[origin]
	st.mu.Unlock()
	if !live && !recovered {
		rec, _, err := s.coldChild(origin, false)
		if err != nil {
			return nil, err
		}
		out = nil
		for _, r := range rec.Results {
			if r.ChildWorkOriginID == origin {
				out = append(out, resultHeader(r))
			}
		}
	}
	if err = checkPendingChildCaptureOrigin(root, origin); err != nil {
		return nil, err
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ResultSequence < out[b].ResultSequence })
	return out, nil
}

// childResultByInvocationOperation finds the child result whose provider
// invocation operation is this id.
func (s *Store) childResultByInvocationOperation(operation seam.OpaqueID) (seam.ChildResultObservation, bool, error) {
	root, err := s.childCapturePendingRoot()
	if err != nil {
		return seam.ChildResultObservation{}, false, err
	}
	if err = checkPendingChildCaptureOperation(root, operation); err != nil {
		return seam.ChildResultObservation{}, false, err
	}
	st, err := s.children()
	if err != nil {
		return seam.ChildResultObservation{}, false, err
	}
	st.mu.Lock()
	var found seam.ChildResultObservation
	var ok bool
	for _, obs := range st.results {
		if obs.OriginalOperationID == operation || obs.Source.OperationID == operation {
			found, ok = obs, true
			break
		}
	}
	st.mu.Unlock()
	if !ok {
		records, err := s.historicalChildren("operation", operation)
		if err != nil {
			return found, false, err
		}
		for _, rec := range records {
			for _, r := range rec.Results {
				if r.ChildWorkOriginID == rec.Admission.WorkOriginID && (r.OriginalOperationID == operation || r.Source.OperationID == operation) {
					found, ok = resultHeader(r), true
					break
				}
			}
		}
	}
	if err = checkPendingChildCaptureOperation(root, operation); err != nil {
		return seam.ChildResultObservation{}, false, err
	}
	return found, ok, nil
}

// inspectFromChildResult answers an inspection for a child that has a
// captured result, from that result alone: the child ran and ended with that
// outcome. It does not claim liveness.
func inspectFromChildResult(out seam.WorkerControlInspection, obs seam.ChildResultObservation) seam.WorkerControlInspection {
	out.WorkOriginID = obs.ChildWorkOriginID
	out.IdentityKind = "child_origin"
	out.Conversation = obs.Child
	out.AcceptedOperationID = obs.OriginalOperationID
	if out.AcceptedOperationID == "" {
		out.AcceptedOperationID = obs.Source.OperationID
	}
	out.State = string(obs.Outcome)
	out.RetainedActive, out.ResultAvailable, out.Outcome = false, true, obs.Outcome
	out.Reason = "retained_terminal_result"
	return out
}
