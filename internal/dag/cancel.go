package dag

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PendingCancelsAll lists every run's cancellations whose outcome has not been recorded, for
// the background delivery that repeats a stop until its response is saved. It also lists an
// answered one whose stop a restart lost before its result was captured: the task is still
// open between two turns and only that stop can end it. It reads the registry in memory, so
// it is cheap and never waits on a run write.
func (s *Store) PendingCancelsAll(_ context.Context) ([]CancelWork, error) {
	var out, answered []CancelWork
	err := s.readAll(func(all []*runRow) error {
		for _, r := range all {
			for _, work := range r.cancels {
				if work.Answered == "" {
					out = append(out, work)
				} else {
					answered = append(answered, work)
				}
			}
		}
		return nil
	})
	for _, work := range answered { // outside the registry lock: this asks the conversation store
		if s.conversations.OpenTaskLostItsStop(work.WorkOriginID) {
			out = append(out, work)
		}
	}
	return out, err
}

func (s *Store) RecordCancelResponse(_ context.Context, runID, attemptID, commandID seam.OpaqueID, response string) error {
	switch response {
	case "stopped_before_admission", string(seam.CancelledBeforeStart), string(seam.CompletedBeforeCancel), string(seam.CancelEffectUnobserved), string(seam.CancelNotFound):
	default:
		return invalid("cancel_response", "Cancellation response is not a qualified request outcome")
	}
	var notices []func()
	defer func() {
		prior := recover()
		defer func() {
			if prior != nil {
				panic(prior)
			}
		}()
		flushRunNotices(&notices)
	}()
	changed := false
	err := s.mutateWithNotices(runID, func(r *runDoc) error {
		err := applyCancelResponse(r, attemptID, commandID, response)
		changed = err == nil
		return err
	}, &notices)
	if err == nil && changed {
		notices = append(notices, func() {
			s.log.Info("DAG cancel response recorded", "module", "dag", "receipt", true, "run_id", runID, "attempt_id", attemptID, "response", response)
		})
	}
	return err
}

// applyCancelResponse changes only the supplied private run copy. It performs
// no I/O or callbacks; a future exact writer must retain that copy and the
// original action rather than running this transition again after uncertainty.
func applyCancelResponse(r *runDoc, attemptID, commandID seam.OpaqueID, response string) error {
	var c *cancelDoc
	for _, x := range r.Cancels {
		if x.CommandID == commandID && x.AttemptID == attemptID {
			c = x
		}
	}
	if c == nil {
		return invalid("cancel_missing", "The cancellation request does not exist.")
	}
	if c.Response == response {
		return errNoChange
	}
	if c.Response != "" {
		return conflict("cancel_response_changed", "The cancellation request already has a recorded response")
	}
	c.Response = response
	if _, a := r.attempt(attemptID); a != nil {
		a.CancelResponse = response
	}
	r.touch()
	r.appendLog("cancel_response", "", string(attemptID), response, "")
	return nil
}
