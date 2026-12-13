package conversation

import (
	"context"
	"encoding/json"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func (w *WorkDispatch) prepareRetainedWork(ctx context.Context, origin dispatchOrigin) (*seam.Accepted, error) {
	claim, err := reserveOwnedCommand(commandOwnerDispatch, w.command.CommandID, workCommandReservationIdentity(w.command, w.producer.identity))
	if err != nil {
		return nil, err
	}
	defer claim.finish(true)
	ctx = withCommandClaim(ctx, claim)
	if prior, replayErr := w.replayDecision(ctx); replayErr != nil || prior != nil {
		return prior, replayErr
	}
	if prior, replayErr := w.replay(ctx); replayErr != nil || prior != nil {
		return prior, replayErr
	}
	if claim.existing {
		return nil, admissionConflict("work_command_owned", "This work command belongs to another retained action.")
	}
	return w.retainedWorkReplay(ctx, origin)
}

// retainedWorkReplay looks for the command in the read windows of the
// conversations whose lines named it in this process (work_replay_window.go).
// The same request found there is a replay: its saved acceptance or decision
// is the answer. Anything else is new work.
func (w *WorkDispatch) retainedWorkReplay(ctx context.Context, _ dispatchOrigin) (*seam.Accepted, error) {
	occurrence, err := w.store.scanRetainedWorkCommand(ctx, w.command.CommandID, w.command.Target.ConversationID)
	if err != nil {
		return nil, typedAdmissionError(err, seam.CodeRouteUnavailable, seam.PhaseRouting, "work_replay_unavailable", "Gormlin could not read this work's conversation.")
	}
	if !occurrence.Found || occurrence.Legacy {
		return nil, nil
	}
	requested, err := json.Marshal(w.command)
	if err != nil {
		return nil, err
	}
	switch {
	case occurrence.Admission != nil:
		if retained, err := json.Marshal(occurrence.Admission.Command); err != nil || string(retained) != string(requested) {
			return nil, nil
		}
		value := occurrence.Admission.Accepted
		return &value, nil
	case occurrence.Decision != nil:
		if retained, err := json.Marshal(occurrence.Decision.Decision.Command); err != nil || string(retained) != string(requested) {
			return nil, nil
		}
		value := occurrence.Decision.Decision.Observation
		return &value, nil
	}
	return nil, nil
}
