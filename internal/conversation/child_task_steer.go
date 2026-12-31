package conversation

import (
	"context"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A steer for a Jobs worker belongs to its task. One that cuts the running
// turn is the next turn's input; none of them ever starts an
// ordinary turn in the worker's conversation, which would run outside the task
// and report to nobody (gormlin_bugs:385, 400).

// taskOriginOf is the Jobs attempt an accepted operation works on.
func taskOriginOf(origin seam.AcceptedOrigin) seam.OpaqueID {
	if origin.Work == nil || origin.Work.Producer.Kind != seam.DAGRunWorkProducerKind {
		return ""
	}
	return origin.Work.WorkOriginID
}

// TaskSteerTarget resolves a steer addressed to any turn of a Jobs attempt to
// the attempt's newest operation, and refuses it when the attempt is over.
func (s *Store) TaskSteerTarget(ctx context.Context, req seam.LiveControlBegin) (seam.OpaqueID, bool, error) {
	_, accepted, err := readAcceptedDispatch(ctx, req.Target.OperationID)
	origin := taskOriginOf(accepted)
	if err != nil || origin == "" || s.taskTurns == nil {
		return "", false, nil // not a Jobs worker's turn; the ordinary path answers
	}
	if err = authorizeLiveControlActor(ctx, req.Actor); err != nil {
		return "", true, err
	}
	f := s.flight()
	f.mu.Lock()
	repeat := f.live[req.CommandID]
	f.mu.Unlock()
	if repeat != nil {
		return repeat.cmd.Target.OperationID, true, nil // a repeat never moves to a later turn
	}
	state, err := s.steerTask(ctx, origin, "")
	if err != nil {
		return "", true, err
	}
	if state.Over != "" {
		s.log.Info("conversation.live_control.task_steer_refused", "module", "conversation", "receipt", true, "command_id", req.CommandID,
			"operation_id", req.Target.OperationID, "child_origin_id", origin, "cause", state.Over, "effect", "nothing was queued and no turn was interrupted")
		return "", true, taskOverRefusal(state.Over)
	}
	operation := req.Target.OperationID
	work.mu.Lock()
	if latest, ok := work.latestInvocationLocked(origin); ok {
		operation = seam.OpaqueID(latest.OperationID)
	}
	work.mu.Unlock()
	return operation, true, nil
}

// steerTask asks the Jobs owner about the attempt. A captured result that
// closed the task says it is over before the run file does.
func (s *Store) steerTask(ctx context.Context, origin seam.OpaqueID, withdrawnBy string) (seam.TaskSteer, error) {
	owner, ok := s.taskTurns.(seam.TaskSteerOwner)
	if !ok {
		return seam.TaskSteer{}, nil
	}
	state, err := owner.SteerTask(ctx, origin, withdrawnBy)
	if err != nil || state.Over != "" {
		return state, err
	}
	rows, err := s.childResultsOf(origin)
	if err != nil {
		return state, err
	}
	if latest := latestStateResult(rows); latest != nil && latest.CloseoutRolloverCommandID == "" && !openTurnRow(latest) {
		state.Over = "the attempt already ended " + string(latest.Outcome)
	}
	return state, nil
}

func taskOverRefusal(over string) error {
	return admissionConflict(seam.CauseTaskOver, "The steer was not sent: "+over+", so no turn of the task will read it. Retry the task to go on with it.")
}

// WithdrawTaskHold closes the attempt's open task_hold for a steer that is
// already queued. When the attempt ended meanwhile the steer leaves the queue.
func (s *Store) WithdrawTaskHold(ctx context.Context, command seam.LiveControlCommand) (*seam.WithdrawnHold, error) {
	state, err := s.steerTask(ctx, taskOriginOf(command.Target.Origin), command.OriginalActor.Name())
	cause := "task_hold_not_withdrawn"
	if err == nil {
		if state.Over == "" {
			return state.WithdrawnHold, nil
		}
		cause, err = seam.CauseTaskOver, taskOverRefusal(state.Over)
	}
	if finishErr := s.FinishInbox(context.WithoutCancel(ctx), []seam.OpaqueID{command.CommandID}, "", seam.InboxStateFailed, cause); finishErr != nil {
		s.log.Error("conversation.inbox.task_steer_unsettled", "module", "conversation", "item_id", command.CommandID, "cause", finishErr.Error(),
			"effect", "the refused steer is still queued")
	}
	return nil, err
}

// KeepForNextTurn leaves a queued steer to the turn after the one it is about
// to cut. It reports false when the running turn already took the steer: then
// there is nothing to cut for.
func (s *Store) KeepForNextTurn(command seam.OpaqueID) bool {
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.inbox[command]
	if r == nil || r.item.State != seam.InboxStatePending || r.claim != nil {
		return false
	}
	r.nextTurn = true
	return true
}

// NoteSteer puts what the steer did on its receipt. Its delivery may
// have been recorded already; that state is kept.
func (s *Store) NoteSteer(command seam.OpaqueID, disposition string, moved []seam.OpaqueID, hold *seam.WithdrawnHold) (seam.LiveControlCommand, error) {
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := f.live[command]
	if rec == nil || rec.cmd.Result == nil {
		return seam.LiveControlCommand{}, admissionProtocol("live_control_missing", "The live-control command was not found.")
	}
	if rec.cmd.Result.Disposition != "" {
		return rec.cmd, nil // a repeat of the same command
	}
	result := *rec.cmd.Result
	result.Disposition, result.MovedJobIDs, result.WithdrawnHold = disposition, moved, hold
	result.LocalCancellationRequested = disposition == seam.LiveDispositionCut
	if disposition == seam.LiveDispositionCut && result.State == seam.LiveControlQueued && result.SteerDelivery != nil {
		delivery := *result.SteerDelivery
		delivery.Boundary = "next_turn"
		result.SteerDelivery, result.Reason = &delivery, "next_turn_carries_text"
	}
	rec.cmd.Result = &result
	rec.addTransition(rec.cmd, rec.cmd.State, rec.cmd.State, disposition, &result)
	return rec.cmd, nil
}

// steeredBy names who ended this turn with a steer: the turn was
// cancelled by one, or answered although one is waiting for the next turn.
func (s *Store) steeredBy(obs seam.ChildResultObservation) string {
	cut := seam.CutBySteer(obs.Outcome, obs.Error)
	if !cut && obs.Outcome != seam.OutcomeCompleted {
		return ""
	}
	f := s.flight()
	f.mu.Lock()
	defer f.mu.Unlock()
	var first *liveRecord
	for id, rec := range f.live {
		item := f.inbox[id]
		if rec.cmd.Action != seam.LiveControlSteer || rec.cmd.Target.OperationID != obs.Source.OperationID || item == nil || !item.nextTurn ||
			(!cut && item.item.State != seam.InboxStatePending) {
			continue
		}
		if first == nil || rec.cmd.CreatedAt.Before(first.cmd.CreatedAt) {
			first = rec
		}
	}
	switch {
	case first != nil:
		return first.cmd.OriginalActor.Name()
	case cut:
		return seam.CancelActorUnattributed
	}
	return ""
}

// withoutNextTurnSteers leaves out what a running turn must not take: the
// steer that is cutting it, and a steer for a task the turn is not
// part of (task is the running turn's own, if any). The caller holds f.mu.
func (f *flightMemory) withoutNextTurnSteers(items []seam.InboxItem, operation, task seam.OpaqueID) []seam.InboxItem {
	kept := make([]seam.InboxItem, 0, len(items))
	for _, item := range items {
		r := f.inbox[item.ItemID]
		if r != nil && r.replay != nil && r.replay.TaskOriginID != "" && task != r.replay.TaskOriginID {
			continue
		}
		if control := f.live[item.ItemID]; r != nil && r.nextTurn && control != nil && control.cmd.Target.OperationID == operation {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

// RefuseLateTaskSteers settles the waiting steers of this conversation that were
// sent to a Jobs task. No ordinary turn takes one, whoever wrote it: it waits
// while its task is open and is refused, on its receipt, once the task is over.
func (s *Store) RefuseLateTaskSteers(ctx context.Context, conversation seam.OpaqueID) {
	s.awaitInboxRestore(ctx)
	f := s.flight()
	origins := map[seam.OpaqueID][]seam.OpaqueID{}
	f.mu.Lock()
	for _, r := range f.pendingOrdered(conversation) {
		if r.replay != nil && r.replay.TaskOriginID != "" {
			origins[r.replay.TaskOriginID] = append(origins[r.replay.TaskOriginID], r.item.ItemID)
		}
	}
	f.mu.Unlock()
	for origin, ids := range origins {
		state, err := s.steerTask(ctx, origin, "")
		if err == nil && state.Over != "" {
			err = s.FinishInbox(ctx, ids, "", seam.InboxStateFailed, seam.CauseTaskOver)
		}
		cause := state.Over
		if err != nil {
			cause = err.Error()
		}
		s.log.Info("conversation.inbox.task_steers_kept_from_ordinary_turn", "module", "conversation", "receipt", true, "conversation_id", conversation,
			"child_origin_id", origin, "item_ids", ids, "task_over", state.Over != "", "cause", cause,
			"effect", "no turn outside the task takes them; they wait for its next turn, or are refused when it is over")
	}
}
