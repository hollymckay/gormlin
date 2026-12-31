package conversation

import (
	"context"
	"slices"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// A Stop that arrives between two turns of a Jobs task has no running
// operation to cancel, but the task is not over: the stop is recorded, so no
// further turn is admitted, and it is the task's outcome (operatorStopOwnsResult).

// stopReachesNextTurn reports whether an origin whose newest operation
// completed still owes its Jobs task another turn that a Stop must prevent.
func (s *Store) stopReachesNextTurn(p *WorkProducer, origin, operation seam.OpaqueID) (bool, error) {
	if s.taskTurns == nil || p.identity.Kind != seam.DAGRunWorkProducerKind {
		return false, nil
	}
	st, err := s.children()
	if err != nil {
		return false, err
	}
	for _, r := range st.originResults(origin) {
		if r.Source.OperationID == operation {
			_, open := st.openTaskTurn(origin)
			return open, nil
		}
	}
	return true, nil // the turn that just ended is not captured yet
}

// TaskStopped reports whether the Jobs task this conversation worked on was
// stopped and no turn has started here since: only the person's message starts
// one, and from then on this is an ordinary chat. A stop of this process counts
// before its result is captured; the saved result says so after a restart.
func (s *Store) TaskStopped(ctx context.Context, conversation seam.OpaqueID) bool {
	admissions, chats, err := s.ReadGoalChildAdmissions(ctx, conversation)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(admissions, func(a seam.ChildAdmission) bool {
		if a.Producer.Kind != seam.DAGRunWorkProducerKind {
			return false
		}
		work.mu.Lock()
		stopped := work.stops[a.WorkOriginID].receipt.CreatedAt
		work.mu.Unlock()
		rows, err := s.childResultsOf(a.WorkOriginID)
		if err != nil {
			childLog(s).Warn("conversation.child.task_stop_read_failed", "module", "conversation", "child_origin_id", a.WorkOriginID, "cause", err.Error())
			return true
		}
		for _, r := range rows {
			if r.Outcome == seam.OutcomeCancelled && r.Source.Kind != childSourceConversation {
				stopped = r.SourceObservedAt
			}
		}
		return !stopped.IsZero() && !slices.ContainsFunc(chats, func(chat seam.OpaqueID) bool {
			lines, _ := s.workReplayWindow(ctx, chat) // a chat that cannot be read stays held
			return slices.ContainsFunc(lines, func(l transcriptFileLine) bool { return l.Kind == "admission" && l.At.After(stopped) })
		})
	})
}

// OpenTaskLostItsStop reports an open Jobs task of an earlier process that runs
// under the work executor again and that no Stop of this process has reached. A
// Stop is held in memory until its result is captured, so one the last process
// answered just before it ended is gone, and the task would wait for it forever.
func (s *Store) OpenTaskLostItsStop(origin seam.OpaqueID) bool {
	if _, open := s.OpenTaskTurn(origin); !open || workInvocationPresent(origin) {
		return false
	}
	if _, err := s.readExecutionEnrollment(origin); err != nil {
		return false // not resumed yet (ResumeOpenTask); its result could not reach the parent
	}
	stop, err := s.childStop(origin)
	return err == nil && stop == nil
}
