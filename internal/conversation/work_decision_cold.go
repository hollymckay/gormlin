package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// readRetainedWorkDecision is the saved work decision of a command, read from
// the read windows of the conversations whose lines named it in this process
// (work_replay_window.go).
func (s *Store) readRetainedWorkDecision(ctx context.Context, producer *WorkProducer, origin, command seam.OpaqueID) (seam.WorkAdmissionDecision, error) {
	var zero seam.WorkAdmissionDecision
	var in seam.OpaqueID
	if producer != nil {
		if owned, err := loadOriginForIdentity(ctx, producer.identity, origin); err == nil {
			in = owned.target.ConversationID
		}
	}
	occurrence, err := s.scanRetainedWorkCommand(ctx, command, in)
	if err != nil {
		return zero, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "work_decision_history", "Gormlin could not read the work decision's conversation.")
	}
	if !occurrence.Found || occurrence.Decision == nil || occurrence.Decision.Decision.WorkOriginID != origin {
		return zero, journalError(seam.CodeRouteUnavailable, "work_decision_history_unknown", "The work decision is not in its conversation's saved history.")
	}
	return occurrence.Decision.Decision, nil
}
