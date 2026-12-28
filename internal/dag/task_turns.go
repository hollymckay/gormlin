package dag

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/childreport"
	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// A Jobs task ends when its worker says so, not when a turn ends (project
// lead, 2026-12-23). A turn that ends without task_complete, or without a
// reviewer's verdict, leaves the attempt open and the host starts another turn
// in the same worker conversation. max_turns and three turns in a row without a
// successful tool call end an attempt that never finishes; that is a failure.

const (
	reportCompleted = string(seam.DAGReportCompleted)
	reportSuggested = string(seam.DAGReportSuggested)
)

var _ seam.TaskTurnOwner = (*Store)(nil)

// JudgeTaskTurn decides what an ended turn was to its task: the task's end, an
// open turn, or the last turn a limit allows. It is the one place where an
// unfinished turn is told from a finished one. The counts come from the saved
// results the caller hands in.
func (s *Store) JudgeTaskTurn(ctx context.Context, obs seam.ChildResultObservation, facts seam.TaskTurnFacts) (seam.ChildResultObservation, error) {
	run, err := s.runOfOrigin(obs.ChildWorkOriginID)
	if err != nil || run == nil {
		return obs, err
	}
	t, a := run.attemptByOrigin(obs.ChildWorkOriginID)
	report, finished := finishedByWorker(t, a)
	before, idle := lastTurn(facts.Earlier)
	turn := seam.TaskTurn{Turn: 1, MaxTurns: t.Spec.MaxTurns, Progress: facts.ToolSucceeded}
	if before != nil {
		if !before.TaskTurn.Open {
			return obs, nil // the attempt already ended; a later turn in its chat is not the task's
		}
		turn.Turn = before.TaskTurn.Turn + 1
	}
	restarted := obs.Source.Kind == "restart_interrupted"
	cancelled := facts.Stopped || a.CancelRequested || run.StopRequested || t.Current != a.ID
	// A turn a steer ended is a turn, but no limit ends the attempt on
	// it: the host cut it off, and the steer's text is owed its own turn.
	steered := facts.SteeredBy != "" && !cancelled
	if facts.ToolSucceeded {
		idle = 0
	} else if !steered {
		idle++
	}
	decision, turnEnd, turnError := "finished", string(seam.OutcomeCompleted), ""
	switch {
	case finished:
		// The worker had finished its task, whatever became of its closing
		// message: a provider failure, a lost stream, a limit that held it, a
		// steer that cut it off, a restart, or a Stop that came later (a report
		// after a Stop is refused, stoppedBeforeReport). What it reported stands.
		if obs.Outcome != seam.OutcomeCompleted {
			turnEnd = string(obs.Outcome)
			if obs.Error != nil {
				turnError = string(obs.Error.Code)
			}
			obs.Outcome, obs.Error, obs.Hold = seam.OutcomeCompleted, nil, nil
		}
		if !facts.FinishOnly && !restarted { // nothing says what else a turn cut by a restart did
			before = nil
		}
		if before != nil && before.FinalAssistantReport == nil {
			// Its final message is in Response, which the store leaves out for a turn an earlier process captured.
			whole, err := s.conversations.ReadChildResultObservation(ctx, seam.ChildResultObservationRequest{ResultID: before.ResultID})
			if err != nil {
				// The task is finished whatever became of an older message: its own report is published and says what is missing.
				s.log.Error("the final message of the turn before could not be read", "module", "dag", "run_id", run.RunID, "task_id", t.ID, "attempt_id", a.ID,
					"turn", before.TaskTurn.Turn, "result_id", before.ResultID, "cause", err.Error(), "effect", "the task's report says so in that message's place")
				missing := seam.TextContent("The final message of the turn before could not be read.")
				whole = *before
				whole.FinalAssistantReport, whole.FinalAssistantContent = &seam.AssistantReportReference{Kind: seam.AssistantReportUnavailable}, &missing
			}
			before = &whole
		}
		if report != "" || before != nil {
			obs = childreport.WithTaskReport(obs, report, before)
		}
	case restarted && a.CancelRequested:
		// The Stop reached the turn and the restart took its result.
		decision, obs.Outcome, obs.Error = "cancelled", seam.OutcomeCancelled, nil
	case obs.Outcome != seam.OutcomeCompleted && !(steered && obs.Outcome == seam.OutcomeCancelled):
		decision = string(obs.Outcome)
	case cancelled:
		// The task was cancelled while this turn ran, and the turn did not
		// finish it: that is the cancel's outcome.
		decision, obs.Outcome = "cancelled", seam.OutcomeCancelled
	case steered:
		decision, turn.Open, turn.InterruptedBy = "interrupted_by_steer", true, facts.SteeredBy
		obs.Outcome, obs.Error = seam.OutcomeCompleted, nil
	case openHold(run, a.ID) != nil:
		// Its question is not answered yet: no limit ends the attempt on it.
		decision, turn.Open = "open", true
	case turn.MaxTurns > 0 && turn.Turn >= turn.MaxTurns:
		decision, turn.EndedBy = "not_finished", seam.TaskEndedByMaxTurns
	case idle >= seam.TaskNoProgressTurns:
		decision, turn.EndedBy = "not_finished", seam.TaskEndedByNoProgress
	default:
		decision, turn.Open = "open", true
	}
	if turn.EndedBy != "" {
		obs.Outcome, obs.Error = seam.OutcomeFailed, notFinishedError(turn)
	}
	obs.TaskTurn = &turn
	s.log.Info("DAG worker turn judged", "module", "dag", "receipt", true, "run_id", run.RunID, "task_id", t.ID, "attempt_id", a.ID,
		"operation_id", obs.Source.OperationID, "decision", decision, "turn", turn.Turn, "max_turns", turn.MaxTurns, "ended_by", turn.EndedBy, "interrupted_by", turn.InterruptedBy,
		"tool_succeeded", facts.ToolSucceeded, "turns_without_progress", idle, "finish_only", facts.FinishOnly, "report_bytes", len(report), "turn_ended", turnEnd, "turn_error", turnError)
	return obs, nil
}

func notFinishedError(turn seam.TaskTurn) *seam.TypedError {
	message := fmt.Sprintf("The task was not finished: %d turns in a row ended without a successful tool call and without task_complete.", seam.TaskNoProgressTurns)
	if turn.EndedBy == seam.TaskEndedByMaxTurns {
		message = fmt.Sprintf("The task was not finished: turn %d ended without task_complete and max_turns is %d.", turn.Turn, turn.MaxTurns)
	}
	return &seam.TypedError{Code: seam.CodeDAGInvalid, Phase: seam.PhaseValidation, Retryability: seam.RetryExplicitPolicyOnly,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionManual, Presentation: seam.PresentationUserAction,
		Message:         message + " Its worktree, commits and conversation are kept. Retry the task to start a new attempt.",
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/dag", Type: seam.CauseNotFinished, Message: turn.EndedBy}}
}

// NextTaskTurn is the host's message for the open task's next turn, or why no
// turn may start now.
func (s *Store) NextTaskTurn(ctx context.Context, origin seam.OpaqueID) (next seam.NextTaskTurn, err error) {
	run, err := s.runOfOrigin(origin)
	if err != nil {
		return next, err
	}
	if run == nil {
		return seam.NextTaskTurn{Wait: "run_missing"}, nil
	}
	t, a := run.attemptByOrigin(origin)
	open, _ := s.conversations.OpenTaskTurn(origin)
	if a.CancelRequested {
		return seam.NextTaskTurn{Wait: "cancel_requested"}, nil
	}
	answer := ""
	for _, h := range run.Holds {
		if h.AttemptID != a.ID {
			continue
		}
		switch {
		case h.State == holdOpen || h.State == holdCancel:
			return seam.NextTaskTurn{Wait: "task_hold_open"}, nil
		case h.Operation == a.lastOwnTurn(open) && h.Ruling != nil && h.Ruling.ReceivedAt == "":
			answer = "Your task_hold was answered after your turn ended: " + h.Ruling.Reply + "\n\n"
		}
	}
	if run.GoalID != "" {
		s.mu.Lock()
		reader := s.goalStates
		s.mu.Unlock()
		// Restart reconciliation can reach an open turn before the goal owner connects.
		if reader == nil {
			return seam.NextTaskTurn{Wait: "goal_state_unavailable"}, nil
		}
		state, err := reader.GoalLifecycleState(ctx, run.GoalID)
		if err != nil {
			return next, err
		}
		if seam.GoalHoldsWork(state) {
			return seam.NextTaskTurn{Wait: seam.CauseGoalNotActive}, nil
		}
	}
	if wait := s.ownCommandWait(ctx, origin, open.CreatedAt, open.Child); wait != "" {
		return seam.NextTaskTurn{Wait: wait}, nil
	}
	return seam.NextTaskTurn{Message: answer + nextTurnMessage(t, a.turn(open.TaskTurn)), Answers: answer != ""}, nil
}

// lastOwnTurn is the operation of the task's own newest turn. open is the
// newest one; a turn in the worker's chat while a hold waits (a job result, a
// person's message) is not the task's, and the answer still goes to the next.
func (a *attemptDoc) lastOwnTurn(open seam.ChildResultObservation) string {
	operation, newest := string(open.Source.OperationID), int64(-1)
	if open.Source.Kind != "conversation_result" {
		return operation
	}
	for _, r := range a.Results {
		if r.Source.Kind == "provider_result" && r.Sequence > newest {
			operation, newest = string(r.Source.OperationID), r.Sequence
		}
	}
	return operation
}

func nextTurnMessage(t *taskDoc, turn int) string {
	name := t.Spec.Title
	if name == "" {
		name = t.Key
	}
	lever, finish := "task_complete", "If everything in your brief is done, call task_complete with your report."
	if t.Spec.Reviews != "" {
		lever, finish = "dag log_verdict", "If your review is done, call dag log_verdict with your decision."
	}
	message := fmt.Sprintf("Your task %q is still open: your last turn ended without %s. %s "+
		"If not, carry on from where you stopped. If you are blocked, use dag task_hold.", name, lever, finish)
	if t.Spec.MaxTurns > 0 {
		message += fmt.Sprintf(" This is turn %d of %d.", turn, t.Spec.MaxTurns)
	}
	return message
}

// finishNote is the sentence every worker receives with its brief.
func finishNote(t *taskDoc) string {
	if t.Spec.Reviews != "" {
		return "This task ends when you call dag log_verdict; a turn that ends without it does not finish the task."
	}
	return "When everything in this brief is done, call task_complete with your report; a turn that ends without it does not finish the task."
}

// turn is the attempt's current turn number. latest is the newest open turn
// when the caller has it from the conversation store, which can be ahead of the
// run file; nil reads the attempt's own saved results.
func (a *attemptDoc) turn(latest *seam.TaskTurn) int {
	turn, open := 0, false
	for _, r := range a.Results {
		if r.Turn > turn {
			turn, open = r.Turn, r.Open
		}
	}
	if latest != nil && latest.Turn > turn {
		turn, open = latest.Turn, latest.Open
	}
	switch {
	case turn == 0 && (a.OperationID != "" || len(a.Results) > 0):
		return 1
	case open && !terminalAttempt(a.State):
		return turn + 1
	}
	return turn
}

// openTurn returns the newest of an attempt's observed results when it left
// the task open. An admission decision says nothing about a turn.
func openTurn(all []seam.ChildResultObservation) *seam.ChildResultObservation {
	var newest *seam.ChildResultObservation
	for i := range all {
		if all[i].Source.Kind != "admission_decision" && (newest == nil || all[i].ResultSequence > newest.ResultSequence) {
			newest = &all[i]
		}
	}
	if newest == nil || !unfinishedTurn(*newest) {
		return nil
	}
	return newest
}

// unfinishedTurn reports a result that ended a turn and not its task.
func unfinishedTurn(obs seam.ChildResultObservation) bool {
	return obs.TaskTurn != nil && obs.TaskTurn.Open
}

// continueOpenTasks runs after a pass committed: an open task a restart left
// between two turns goes back under the work executor, which also delivers its
// result if a cancel ends it there, and one that waited for a hold or its goal
// is offered to it again. The executor asks NextTaskTurn before it starts
// anything, so repeating this is harmless.
func (s *Store) continueOpenTasks(ctx context.Context, runID seam.OpaqueID, seen []observed) error {
	signalled := false
	var producer *conversation.WorkProducer
	for _, o := range seen {
		if o.open == nil || o.latest.ResultID != "" || o.live {
			continue
		}
		signalled = signalled || o.wait == ""
		if o.invoked {
			continue
		}
		if producer == nil {
			var err error
			if producer, _, err = s.OpenWorkProducer(ctx, s.lifetime, runID); err != nil {
				return err
			}
		}
		if _, err := s.conversations.ResumeOpenTask(ctx, producer, o.origin, s.configuration.Current().Revision); err != nil {
			return fmt.Errorf("resume the open task of attempt %s: %w", o.attempt, err)
		}
	}
	if signalled {
		s.conversations.SignalTaskTurn()
	}
	return nil
}

// openWaitsForGoal reports an open task whose next turn waits for the run's
// goal to be active again (observeAttempt records the wait as its reason).
func openWaitsForGoal(t *taskDoc) bool {
	return t.State == "running" && seam.GoalNotActiveReason(t.Reason)
}
