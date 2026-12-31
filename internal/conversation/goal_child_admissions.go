package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The caller holds st.mu. Keep immutable assignments even if archived later.
func (st *childState) indexGoalChildAdmission(admission seam.ChildAdmission) {
	conversation := admission.Child.ConversationID
	if conversation == "" {
		return
	}
	if st.goalChildAdmissions == nil {
		st.goalChildAdmissions = make(map[seam.OpaqueID]map[seam.OpaqueID]seam.ChildAdmission)
	}
	if st.goalChildAdmissions[conversation] == nil {
		st.goalChildAdmissions[conversation] = make(map[seam.OpaqueID]seam.ChildAdmission)
	}
	st.goalChildAdmissions[conversation][admission.WorkOriginID] = admission
}

// ReadGoalChildAdmissions reads saved assignments for this chat and committed
// predecessors from the kept index. It does not open a transcript.
func (s *Store) ReadGoalChildAdmissions(ctx context.Context, conversation seam.OpaqueID) ([]seam.ChildAdmission, []seam.OpaqueID, error) {
	if err := s.LoadChildOrigins(); err != nil {
		return nil, nil, err
	}
	st, err := s.childStateEntry()
	if err != nil {
		return nil, nil, err
	}
	chain, err := recordedConversationPredecessors(ctx, conversation)
	if err != nil {
		return nil, nil, err
	}

	var out []seam.ChildAdmission
	for _, id := range chain {
		st.mu.Lock()
		known := make(map[seam.OpaqueID]bool)
		for _, admission := range st.goalChildAdmissions[id] {
			out = append(out, admission)
			known[admission.WorkOriginID] = true
		}
		st.mu.Unlock()
		origins, err := s.childPointers("chat", id)
		if err != nil {
			return nil, nil, err
		}
		for _, origin := range origins {
			if known[origin] {
				continue
			}
			rec, found, err := s.coldChild(origin, true)
			if err != nil {
				return nil, nil, err
			}
			if found && rec.Admission.Child.ConversationID == id {
				out = append(out, rec.Admission)
			}
		}
	}
	return out, chain, nil
}
