package alerts

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ResolveActivation decides what an activation identity currently points at.
//
// A hold's current state outranks the event's retention: a job that is no
// longer held has been decided, and reporting its old event as "available"
// would send the operator to a decision they already made.
func (s *Store) ResolveActivation(ctx context.Context, activation Activation) (seam.AlertActivation, error) {
	out := seam.AlertActivation{
		EventID: activation.EventID, EventKind: activation.EventKind,
		HoldID: activation.HoldID, HoldGeneration: activation.HoldGeneration,
		RunID: activation.RunID, TaskID: activation.TaskID, AttemptID: activation.AttemptID,
		PolicyParkID: activation.PolicyParkID, OperationID: activation.OperationID, ConversationID: activation.ConversationID,
		Target: seam.AlertActivationUnavailable,
	}
	if s == nil || s.homes == nil {
		out.Reason = "The alerts projection authority is unavailable."
		return out, fmt.Errorf("alerts: projection authority unavailable")
	}
	if activation.PolicyParkID != "" {
		return s.resolvePolicyPark(activation, out), nil
	}
	if activation.HoldID != "" {
		job, err := s.homes.Jobs.Read(activation.HoldID)
		switch {
		case err != nil && jobfiles.IsMissing(err):
			out.Reason = "The hold this notification named is no longer retained."
			return out, nil
		case err != nil:
			out.Reason = "The current state of this hold is unavailable."
			return out, err
		}
		state := holdStateOpen
		if job.State != jobfiles.StateHeld {
			state = "settled"
		}
		out.HoldState, out.CurrentHoldGeneration = state, 1
		if state != holdStateOpen {
			out.Target = seam.AlertActivationSettled
			return out, nil
		}
		if activation.HoldGenerationSet && out.CurrentHoldGeneration != activation.HoldGeneration {
			out.Target = seam.AlertActivationReplaced
			return out, nil
		}
	}
	events, err := s.events(s.liveRuns(activation.EventID))
	if err != nil {
		out.Reason = "Retained alert events are unavailable."
		return out, err
	}
	for _, event := range events {
		if event.ID != activation.EventID {
			continue
		}
		out.Target = seam.AlertActivationAvailable
		// The event's own coordinates win over the notification's: the
		// notification is older than this read.
		out.EventKind, out.RunID, out.TaskID, out.AttemptID = event.EventKind, event.RunID, event.TaskID, event.AttemptID
		return out, nil
	}
	out.Reason = "The event this notification named was not found in this profile."
	return out, nil
}

// resolvePolicyPark checks a policy-park notification against the parks the
// conversation owner recorded in this process.
func (s *Store) resolvePolicyPark(activation Activation, out seam.AlertActivation) seam.AlertActivation {
	s.mu.Lock()
	event, ok := s.recorded[activation.EventID]
	s.mu.Unlock()
	switch {
	case !ok:
		out.Reason = "The policy park this notification named is no longer active."
	case event.PolicyParkID != activation.PolicyParkID || event.OperationID != activation.OperationID || event.ConversationID != activation.ConversationID:
		out.Reason = "The policy park this notification named has a different identity."
	default:
		out.Target, out.Reason = seam.AlertActivationAvailable, ""
	}
	s.log.Info("alerts policy park activation resolved", "module", "alerts", "event_id", activation.EventID, "target", out.Target, "reason", out.Reason)
	return out
}

// holdStateOpen is the only hold state that still waits for an operator ruling.
const holdStateOpen = "open"
