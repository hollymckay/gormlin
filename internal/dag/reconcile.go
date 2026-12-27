package dag

import (
	"fmt"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// applyObserved records new results and the attempt's state on r.
func (s *Store) applyObserved(r *runDoc, o observed) bool {
	return s.applyObservedWithLogger(s.log, nil, r, o)
}

// applyObservedWithLogger records o on r; each attempt or task change it makes
// is added to rec, which Reconcile writes once the run file holds it.
func (s *Store) applyObservedWithLogger(log *slog.Logger, rec *transitions, r *runDoc, o observed) bool {
	t, a := r.attempt(o.attempt)
	if a == nil {
		return false
	}
	changed := false
	known := map[seam.OpaqueID]bool{}
	for _, res := range a.Results {
		known[res.ResultID] = true
	}
	for _, obs := range o.observations {
		if known[obs.ResultID] {
			continue
		}
		a.Results = append(a.Results, resultDoc{ResultID: obs.ResultID, ReceiptID: obs.ReceiptID, Sequence: obs.ResultSequence, Source: obs.Source,
			Outcome: string(obs.Outcome), ObservedAt: obs.SourceObservedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
		if turn := obs.TaskTurn; turn != nil {
			row := &a.Results[len(a.Results)-1]
			row.Turn, row.Open = turn.Turn, turn.Open
			switch {
			case turn.InterruptedBy != "":
				r.appendLog("turn_interrupted_by_steer", string(t.ID), string(a.ID), fmt.Sprintf("turn %d interrupted by a steer from %s", turn.Turn, turn.InterruptedBy), "")
			case turn.Open:
				r.appendLog("turn_ended_task_open", string(t.ID), string(a.ID), fmt.Sprintf("turn %d ended without task_complete", turn.Turn), "")
			}
		}
		known[obs.ResultID] = true
		changed = true
	}
	if o.operation != "" && o.operation != a.OperationID {
		a.OperationID = o.operation
		changed = true
	}
	current := t.Current == a.ID && t.QueuedRetry == nil && !settledByStop(r, t) && !settledWhileHeld(t) && !heldForWorktree(t)
	if current {
		if handled, stallChanged := s.observeDispatchStall(log, r, t, a, o); handled || stallChanged {
			if handled {
				return changed || stallChanged
			}
			changed = true
		}
	}
	if o.latest.ResultID != "" {
		state := string(o.latest.Outcome)
		if state != a.State {
			reason := resultReason(o.latest)
			a.State, a.Reason = state, reason
			if current && (state != string(seam.OutcomeFailed) || !s.waitOnTransientFailure(log, r, t, a, o.latest, reason)) {
				t.State, t.Reason = state, reason
			}
			r.appendLog("attempt_reconciled", string(t.ID), string(a.ID), reason, o.latest.Outcome)
			rec.add(transition{name: "attempt_reconciled", task: t.ID, attempt: a.ID, operation: a.OperationID, fields: []slog.Attr{
				slog.String("attempt_state", state), slog.String("task_state", t.State),
				slog.String("reason", reason), slog.Any("result_source", o.latest.Source.Kind), slog.String("result_id", string(o.latest.ResultID))}})
			changed = true
		}
		return changed
	}
	if n := len(a.Results); n > 0 && len(o.observations) == 0 && !o.invoked {
		// In-process results end with the host. When this process has seen
		// nothing of the attempt and it has not been invoked again, its own
		// retained results record how it ended, so a run from an earlier
		// process keeps its outcome instead of being re-derived as pending.
		state := a.Results[n-1].Outcome
		waiting := t.waitingToRetry() // its failed attempt is the cause of the wait, not the task's end
		if state != a.State || (current && !waiting && state != t.State) {
			a.State = state
			if current && !waiting {
				t.State = state
			}
			changed = true
		}
		return changed
	}
	if !current {
		return changed
	}
	if activeHold(r, a.ID) {
		holdChanged := false
		if !terminalAttempt(a.State) && (a.State != "held" || a.Reason != "operator_wait") {
			a.State, a.Reason = "held", "operator_wait"
			holdChanged = true
		}
		if !terminalAttempt(t.State) && (t.State != "held" || t.Reason != "operator_wait") {
			t.State, t.Reason = "held", "operator_wait"
			holdChanged = true
		}
		if holdChanged {
			changed = true
			rec.add(transition{name: "worker_hold", held: true, task: t.ID, attempt: a.ID, operation: a.OperationID, cause: holdCause("operator_wait"), fields: []slog.Attr{
				slog.Int64("run_revision", r.Revision), slog.Uint64("attempt_config_revision", a.ConfigRevision),
				slog.String("task_state", t.State), slog.String("attempt_state", a.State)}})
		}
		return changed
	}
	state := "pending"
	if o.invoked || o.open != nil {
		state = "running" // an open task between two turns is running too
	}
	if goalWait := seam.GoalNotActiveReason(o.wait); goalWait != openWaitsForGoal(t) {
		t.Reason = ""
		if goalWait {
			t.Reason = o.wait
		}
		changed = true
	}
	if a.Reason == "operator_wait" || t.Reason == "operator_wait" || a.State != state {
		a.State, t.State = state, state
		if a.Reason == "operator_wait" {
			a.Reason = ""
		}
		if t.Reason == "operator_wait" {
			t.Reason = ""
		}
		changed = true
	}
	return changed
}

// settleHolds closes active holds whose attempt reached a terminal result.
// It never manufactures an outcome from a dead worker.
func settleHolds(r *runDoc, seen []observed) bool {
	changed := false
	for _, h := range r.Holds {
		if h.State != holdOpen && h.State != holdRuled && h.State != holdCancel {
			continue
		}
		_, asked := r.attempt(h.AttemptID)
		if asked == nil {
			continue
		}
		for _, o := range seen {
			if o.attempt == h.AttemptID && o.open != nil && !o.live && h.State == holdRuled && h.Operation == asked.lastOwnTurn(*o.open) {
				// The turn that asked ended before it read the ruling. The next
				// turn of the task opens with it (NextTaskTurn).
				h.State, h.UpdatedAt = holdReleased, now()
				h.Generation++
				r.appendLog("worker_hold_released", string(h.TaskID), string(h.AttemptID), "ruling_goes_to_the_next_turn", "")
				changed = true
				break
			}
			if withdrawnBySteer(h, o) {
				h.State, h.UpdatedAt = holdWithdrawn, now()
				h.Generation++
				r.appendLog("worker_hold_withdrawn", string(h.TaskID), string(h.AttemptID), "its turn was interrupted by a steer from "+o.open.TaskTurn.InterruptedBy, "")
				changed = true
				break
			}
			if o.attempt != h.AttemptID || o.latest.ResultID == "" {
				continue
			}
			state := string(o.latest.Outcome)
			if !terminalAttempt(state) {
				continue
			}
			h.State, h.UpdatedAt = state, now()
			h.Generation++
			r.appendLog("worker_hold_settled", string(h.TaskID), string(h.AttemptID), state, "")
			changed = true
		}
	}
	return changed
}

// refreshReadyTasks readies pending tasks whose parents all completed with a
// completed result.
func refreshReadyTasks(r *runDoc) bool {
	if r.StopRequested {
		return false
	}
	changed := false
	for _, t := range r.Tasks {
		if t.State != "pending" || t.Current != "" {
			continue
		}
		parents := map[seam.OpaqueID]bool{}
		for _, e := range r.Edges {
			if e.Child == t.ID {
				parents[e.Parent] = true
			}
		}
		settled := 0
		for p := range parents {
			pt := r.task(p)
			if pt == nil || pt.State != "completed" {
				continue
			}
			if a := r.currentAttempt(pt); a != nil && hasOutcome(a, string(seam.OutcomeCompleted)) {
				settled++
			}
		}
		if len(parents) > 0 && settled == len(parents) {
			t.State, t.Reason = "ready", ""
			r.appendLog("task_ready", string(t.ID), "", "dependencies_settled", "")
			changed = true
		}
	}
	return changed
}

func hasOutcome(a *attemptDoc, outcome string) bool {
	for _, res := range a.Results {
		if res.Outcome == outcome {
			return true
		}
	}
	return false
}

// refreshRunState derives the run state from its tasks.
func refreshRunState(r *runDoc) bool {
	var total, done, failed, cancelled, blocked, readyRunning, pendingAttempt int
	for _, t := range r.Tasks {
		total++
		switch {
		case (t.QueuedRetry != nil && t.QueuedRetry.Blocked != "") || t.Reason == reasonRetryChildUnconfirmed:
			blocked++
		case t.QueuedRetry != nil:
			pendingAttempt++
		case t.State == "completed":
			done++
		case t.State == "failed":
			failed++
		case t.State == "cancelled":
			cancelled++
		case t.State == "running" || t.State == "ready":
			readyRunning++
		case t.State == "pending" && t.Current != "" && !reviewsHeldForWorktree(r, t):
			pendingAttempt++
		case t.State == "pending" || t.State == "held" || t.State == string(seam.OutcomeInterrupted):
			blocked++
		}
	}
	state := "running"
	if total > 0 && done == total {
		state = "completed"
	} else if total > 0 && done+failed+cancelled == total {
		if failed > 0 {
			state = "failed"
		} else {
			state = "cancelled"
		}
	} else if blocked > 0 && readyRunning == 0 && pendingAttempt == 0 && !r.StopRequested {
		// A stopped run is never held: nothing in it waits on the operator.
		// It is stopping until its last live attempt reports, then it ends.
		state = "held"
		if cutOffUnfinished(r) {
			state = "interrupted"
		}
	} else if failed > 0 && readyRunning == 0 && pendingAttempt == 0 && blocked == 0 {
		state = "failed"
	}
	if r.State == state {
		return false
	}
	r.State = state
	r.EndedAt = ""
	if state == "completed" || state == "failed" || state == "cancelled" {
		r.EndedAt = now() // the worktree age policy counts from here (worktree_sweep.go)
	}
	return true
}

// cutOffUnfinished reports whether a run with nothing running ended because
// tasks were cut off before they finished, as a restart does, while nothing in
// it is held. Such a run asks no question: it ended unfinished until the agent
// that started it, or the person, retries a task or stops it. Dependents of a
// cut-off task keep waiting.
func cutOffUnfinished(r *runDoc) bool {
	cut := false
	for _, t := range r.Tasks {
		if t.State == "held" || t.QueuedRetry != nil || t.Reason == reasonRetryChildUnconfirmed {
			return false
		}
		cut = cut || t.State == string(seam.OutcomeInterrupted)
	}
	return cut && !r.StopRequested
}
