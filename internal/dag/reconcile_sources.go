package dag

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// effectiveAttempt is the one source-selection authority used by reconcile,
// dependency admission, and explicit retry. Empty observation means that no
// currently qualified lifecycle source exists for this exact retained child.
// r is a private copy: this reads the conversation store and must not run
// under the registry mutex.
func (s *Store) effectiveAttempt(ctx context.Context, producer *conversation.WorkProducer, r *runDoc, taskID, attemptID seam.OpaqueID) (seam.ChildResultObservation, error) {
	all, err := s.attemptObservations(ctx, producer, r, taskID, attemptID)
	if err != nil {
		return seam.ChildResultObservation{}, err
	}
	return s.effectiveObservation(ctx, all)
}

func (s *Store) effectiveObservation(ctx context.Context, all []seam.ChildResultObservation) (seam.ChildResultObservation, error) {
	best := seam.ChildResultObservation{}
	for _, obs := range all {
		ok, err := s.effectiveSource(ctx, obs.Producer, obs.ChildWorkOriginID, obs)
		if err != nil {
			return seam.ChildResultObservation{}, err
		}
		if ok && preferredObservation(best, obs) {
			best = obs
		}
	}
	return best, nil
}

func (s *Store) attemptObservations(ctx context.Context, producer *conversation.WorkProducer, r *runDoc, taskID, attemptID seam.OpaqueID) ([]seam.ChildResultObservation, error) {
	t, a := r.attempt(attemptID)
	if a == nil || t.ID != taskID {
		return nil, invalid("attempt_missing", "The DAG attempt does not belong to this task.")
	}
	if a.Admission == nil && (a.AdmissionPending != nil || a.AdmissionAborted) {
		return nil, nil
	}
	if a.WorkOriginID == "" {
		return nil, nil
	}
	ids, err := s.joinChildResultIDs(ctx, producerIdentityForRun(r), a.WorkOriginID)
	if err != nil {
		return nil, err
	}
	out := []seam.ChildResultObservation{}
	for _, id := range ids {
		obs, e := s.conversations.ReadChildResultHeader(ctx, producer, id)
		if e != nil {
			return nil, e
		}
		out = append(out, obs)
	}
	return out, nil
}

// A saved observation belongs to the assignment that supplied it. Selection
// only needs the live invocation or plan that can supersede that outcome.
func (s *Store) effectiveSource(ctx context.Context, id seam.WorkProducerIdentity, origin seam.OpaqueID, obs seam.ChildResultObservation) (bool, error) {
	// An ended turn that left the task open is a handoff to the next turn, like
	// a rollover closeout below: never the task's result.
	if sourceRank(obs) == 0 || unfinishedTurn(obs) {
		return false, nil
	}
	if obs.Source.Kind == "restart_interrupted" {
		return true, nil
	}
	if obs.Source.Kind != "admission_decision" {
		active, err := s.conversations.WorkInvocationPresence(origin)
		if err != nil {
			return false, err
		}
		if !active {
			closeout, err := s.leftBehindRolloverCloseout(ctx, obs)
			return !closeout && err == nil, err
		}
		latest, found, err := readDAGInvocation(ctx, s.conversations, id, origin, "")
		if err != nil {
			return false, err
		}
		if !found {
			return obs.Source.Kind == "unadmitted_stop", nil
		}
		if latest.Invocation.Accepted.OperationID != obs.Source.OperationID {
			return false, nil
		}
		// A handoff closeout cannot satisfy dependencies in the gap before its
		// recorded successor is accepted. Historical sources remain readable.
		return latest.Rollover == nil || obs.Outcome != seam.OutcomeCompleted, nil
	}
	has, err := s.joinOriginHasInvocation(ctx, origin)
	if err != nil || (has && !s.refusedNextTurn(origin, obs)) {
		return false, err
	}
	plan, found, err := s.joinLatestPlanCommand(ctx, origin)
	if err != nil || !found {
		return false, err
	}
	return plan == string(obs.Source.DecisionCommandID), nil
}

// refusedNextTurn reports a decision that refused the next turn of an open task
// for good: no further turn will run, so the refusal is the attempt's outcome.
// A stale target or a busy conversation is planned again instead.
func (s *Store) refusedNextTurn(origin seam.OpaqueID, obs seam.ChildResultObservation) bool {
	open, isOpen := s.conversations.OpenTaskTurn(origin)
	if !isOpen || obs.ResultSequence < open.ResultSequence || obs.Error == nil {
		return false
	}
	switch obs.Error.Code {
	case seam.CodeGenerationStale, seam.CodeConfigStale, seam.CodeConversationBusy:
		return false
	}
	return true
}

func (s *Store) invocationOperation(ctx context.Context, id seam.WorkProducerIdentity, origin seam.OpaqueID) (string, error) {
	latest, found, err := readDAGInvocation(ctx, s.conversations, id, origin, "")
	if err != nil || !found {
		return "", err
	}
	return string(latest.Invocation.Accepted.OperationID), nil
}

// leftBehindRolloverCloseout applies the live rule to a result whose
// invocation did not survive a restart: a completed closeout of a context
// rollover is a historical handoff, not the task's result, until the
// successor's own result exists. The rollover is read from the successor's
// transcript fact; a rollover that never committed left no record.
func (s *Store) leftBehindRolloverCloseout(ctx context.Context, obs seam.ChildResultObservation) (bool, error) {
	if obs.Outcome != seam.OutcomeCompleted {
		return false, nil
	}
	// The retained result carries the rollover it closed out. Results written
	// before that field existed carry none and keep the committed-rollover
	// check below, which cannot see a rollover that never committed.
	if s.closeoutOf != nil {
		if _, marked := s.closeoutOf(obs.ResultID); marked {
			return true, nil
		}
	} else if _, marked := s.conversations.ChildResultCloseoutRollover(obs.ResultID); marked {
		return true, nil
	}
	if s.hasRollover != nil {
		return s.hasRollover(obs.Source.OperationID), nil
	}
	return s.conversations.OperationHasRollover(ctx, obs.Source.OperationID)
}
