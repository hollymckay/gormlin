package conversation

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A Jobs worker's turn is not its task's end. A turn that ends without
// task_complete is a handoff to the next turn of the same task, the same kind
// of fact as a rollover closeout (child_result_closeout.go): the result stays
// on the child, marked open, and the work origin continues in another turn.
// The Jobs authority decides it once, when the result is captured, and the
// saved mark is what every reader uses, in this process and after a restart.

// SetTaskTurnOwner installs the Jobs authority that judges its workers' turns.
// It is set once, before the store is shared.
func (s *Store) SetTaskTurnOwner(owner seam.TaskTurnOwner) { s.taskTurns = owner }

// taskTurnFacts reads what a run's tool calls say about the turn. It is taken
// before the run is cut out of the result.
func taskTurnFacts(run *seam.Content) seam.TaskTurnFacts {
	var facts seam.TaskTurnFacts
	if run == nil {
		return facts
	}
	calls, finishing := 0, 0
	for _, b := range run.Blocks {
		if call := b.ToolCall; b.Type == seam.ContentBlockToolUse && call != nil {
			calls++
			if finishesTask(*call) {
				finishing++
			}
		}
		if b.Type == seam.ContentBlockToolResult && b.ToolResult != nil && !b.ToolResult.IsError {
			facts.ToolSucceeded = true
		}
	}
	facts.FinishOnly = calls > 0 && calls == finishing
	return facts
}

// finishesTask reports the calls that finish a Jobs task: task_complete, and a
// reviewer's dag log_verdict.
func finishesTask(call seam.ToolCall) bool {
	if call.Name == seam.TaskCompleteTool {
		return true
	}
	var args struct {
		Action string `json:"action"`
	}
	return call.Name == "dag" && json.Unmarshal(call.Arguments, &args) == nil && args.Action == "log_verdict"
}

// judgeTaskTurn asks the Jobs authority what a captured turn was to its task.
// A rollover closeout is not a turn's end: the turn goes on in the successor.
// The caller holds childCloseoutMu, so results of one origin are judged in order.
func (s *Store) judgeTaskTurn(ctx context.Context, st *childState, obs seam.ChildResultObservation, facts seam.TaskTurnFacts) (seam.ChildResultObservation, error) {
	if s.taskTurns == nil || obs.Producer.Kind != seam.DAGRunWorkProducerKind || obs.CloseoutRolloverCommandID != "" ||
		(obs.Source.Kind != childSourceProvider && obs.Source.Kind != childSourceRestart) {
		return obs, nil
	}
	facts.Earlier, facts.SteeredBy = st.originResults(obs.ChildWorkOriginID), s.steeredBy(obs)
	work.mu.Lock()
	stop, stopped := work.stops[obs.ChildWorkOriginID]
	work.mu.Unlock()
	// A stop recorded between two turns is its own result; the turn before it
	// stays what it was.
	facts.Stopped = stopped && !operatorStopOwnsResult(stop)
	return s.taskTurns.JudgeTaskTurn(ctx, obs, facts)
}

// originResults are the origin's captured results, oldest first.
func (st *childState) originResults(origin seam.OpaqueID) []seam.ChildResultObservation {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []seam.ChildResultObservation
	for _, r := range st.results {
		if r.ChildWorkOriginID != origin {
			continue
		}
		at := len(out)
		for at > 0 && out[at-1].ResultSequence > r.ResultSequence {
			at--
		}
		out = append(out, seam.ChildResultObservation{})
		copy(out[at+1:], out[at:])
		out[at] = r
	}
	return out
}

// openTaskTurn returns the origin's newest captured result when it is an open
// Jobs turn: the task goes on and no turn runs or has ended since. A newest
// invocation with no captured result is such a turn, and what it was to the
// task is not decided yet. After a restart no invocation is retained.
func (st *childState) openTaskTurn(origin seam.OpaqueID) (seam.ChildResultObservation, bool) {
	results := st.originResults(origin)
	latest := latestStateResult(results)
	if !openTurnRow(latest) {
		return seam.ChildResultObservation{}, false
	}
	work.mu.Lock()
	newest, invoked := work.latestInvocationLocked(origin)
	work.mu.Unlock()
	if invoked && !slices.ContainsFunc(results, func(r seam.ChildResultObservation) bool { return string(r.Source.OperationID) == newest.OperationID }) {
		slog.Debug("conversation.child.newest_turn_not_captured", "module", "conversation", "child_origin_id", origin,
			"operation_id", newest.OperationID, "captured_turn", latest.TaskTurn.Turn, "effect", "the task's next turn is not decided until that turn's result is captured")
		return seam.ChildResultObservation{}, false
	}
	return *latest, true
}

// OpenTaskTurn returns the origin's newest captured result when it left its
// Jobs task open.
func (s *Store) OpenTaskTurn(origin seam.OpaqueID) (seam.ChildResultObservation, bool) {
	st, err := s.children()
	if err != nil {
		return seam.ChildResultObservation{}, false
	}
	return st.openTaskTurn(origin)
}

// openTurnTarget is where the next turn of an open task runs: the conversation
// of the origin's newest invocation, or after a restart the child's, followed
// through any committed rollover.
func openTurnTarget(ctx context.Context, origin seam.OpaqueID, child seam.ConversationCoordinate) (seam.ConversationCoordinate, error) {
	work.mu.Lock()
	if latest, ok := work.latestInvocationLocked(origin); ok {
		child.ConversationID = latest.Invocation.Accepted.ConversationID
		child.StandingAgentID = latest.Invocation.Accepted.StandingAgentID
	}
	work.mu.Unlock()
	destination, _, err := inboxDestination(ctx, child)
	return destination, err
}

// SignalTaskTurn tells the work executor that an open task may have become
// free to go on (its hold was answered, its goal is active again).
func (s *Store) SignalTaskTurn() { signalWork(WorkChangeTaskTurn) }

// ResumeOpenTask puts a Jobs worker that a restart left between two turns back
// under the work executor, which starts the next turn as it would have. It
// reports false when the child is not in that state: a worker the restart cut
// off mid-turn stays interrupted.
func (s *Store) ResumeOpenTask(ctx context.Context, producer *WorkProducer, origin seam.OpaqueID, configRevision uint64) (bool, error) {
	if err := producer.validFor(s); err != nil {
		return false, err
	}
	st, err := s.children()
	if err != nil {
		return false, err
	}
	open, ok := st.openTaskTurn(origin)
	if !ok {
		return false, nil
	}
	if _, err := s.readExecutionEnrollment(origin); err == nil {
		return false, nil
	}
	st.mu.Lock()
	rec, found := st.origins[origin]
	st.mu.Unlock()
	if !found || rec.Delivery == nil {
		return false, nil
	}
	// The start settlement may not have reached this child yet; its rule decides.
	if evidence, err := s.childStartEvidence(origin); err != nil || evidence != RestartTaskOpen {
		return false, err
	}
	enroll := *rec.Delivery
	enroll.ExpectedConfigRevision = configRevision
	if _, err := s.EnrollWorkExecution(ctx, producer, enroll); err != nil {
		return false, err
	}
	st.mu.Lock()
	delete(st.bootOrigins, origin) // this process runs the child again
	st.mu.Unlock()
	s.log.Info("conversation.child.task_resumed", "module", "conversation", "receipt", true, "child_origin_id", origin,
		"turn", open.TaskTurn.Turn, "previous_operation_id", open.Source.OperationID,
		"effect", "the restart fell between two turns; the task's next turn starts in the same conversation")
	return true, nil
}

// TaskTurnOwnsInbox reports whether input waiting in this conversation belongs
// to the next turn of an open Jobs task. That turn takes it in place of the
// host's message; an ordinary inbox turn would run outside the task.
func (s *Store) TaskTurnOwnsInbox(ctx context.Context, conversation seam.OpaqueID) bool {
	if s.taskTurns == nil {
		return false
	}
	origin, operation := workerOriginOf(conversation)
	if origin == "" {
		if origin, operation = s.openTaskIn(ctx, conversation); origin == "" {
			return false
		}
	}
	if _, continued := rolloverFromSource(operation); continued {
		signalWork(WorkChangeTaskTurn)
		return true // the task goes on in the rollover's successor, which takes the input
	}
	st, err := s.children()
	if err != nil {
		return false
	}
	st.mu.Lock()
	captured := false
	for _, r := range st.results {
		captured = captured || r.ChildWorkOriginID == origin && r.Source.OperationID == operation
	}
	st.mu.Unlock()
	owns, wait := !captured, "result_not_captured"
	if captured {
		if _, open := st.openTaskTurn(origin); !open {
			return false
		}
		next, err := s.taskTurns.NextTaskTurn(ctx, origin)
		if wait = next.Wait; err != nil {
			wait = err.Error()
		}
		owns = wait == ""
	}
	s.log.Debug("conversation.inbox.task_turn_owner", "module", "conversation", "conversation_id", conversation, "child_origin_id", origin,
		"operation_id", operation, "owned", owns, "cause", wait)
	if owns {
		signalWork(WorkChangeTaskTurn)
	}
	return owns
}

// workerOriginOf finds the Jobs worker whose newest invocation ran in this
// conversation or handed off into it.
func workerOriginOf(conversation seam.OpaqueID) (origin, operation seam.OpaqueID) {
	work.mu.Lock()
	latest := map[seam.OpaqueID]workInvocationStored{}
	for id, entry := range work.origins {
		if entry.producer.Kind != seam.DAGRunWorkProducerKind {
			continue
		}
		if _, stopped := work.stops[id]; stopped {
			continue
		}
		if inv, ok := work.latestInvocationLocked(id); ok {
			latest[id] = inv
		}
	}
	work.mu.Unlock()
	for id, inv := range latest {
		op := seam.OpaqueID(inv.OperationID)
		if inv.Invocation.Accepted.ConversationID == conversation {
			return id, op
		}
		if view, found := rolloverFromSource(op); found && view.Successor != nil && view.Successor.ConversationID == conversation {
			return id, op
		}
	}
	return "", ""
}

// openTaskIn finds the open Jobs task that goes on in this conversation when
// no turn of it ran in this process: a restart fell between two turns, and its
// saved results stand in for the invocation.
func (s *Store) openTaskIn(ctx context.Context, conversation seam.OpaqueID) (origin, operation seam.OpaqueID) {
	st, err := s.children()
	if err != nil {
		return "", ""
	}
	open := map[seam.OpaqueID]bool{}
	st.mu.Lock()
	for _, r := range st.results {
		if openTurnRow(&r) {
			open[r.ChildWorkOriginID] = true
		}
	}
	st.mu.Unlock()
	for id := range open {
		last, still := st.openTaskTurn(id)
		if !still || workInvocationPresent(id) {
			continue
		}
		if target, err := openTurnTarget(ctx, id, last.Child); err == nil && target.ConversationID == conversation {
			return id, last.Source.OperationID
		}
	}
	return "", ""
}
