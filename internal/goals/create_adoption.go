package goals

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// adoptCreatingOperation puts the operation whose tool call created a goal
// under that goal from the create revision on. The operation was selected
// before the goal existed, so it holds a no-goal selection; without this the
// work it starts later in the turn (command jobs, spawned children, DAG runs)
// is not the goal's child work, and its boundary is not the goal's, so the goal
// continues at once with nothing to wait on. The caller holds the new goal's lock.
func (s *Store) adoptCreatingOperation(g *goal, caller seam.GoalCommandContext, revision uint64, at time.Time) {
	if caller.SourceOperationID == "" || caller.Actor != seam.GoalActorPrimaryAgent {
		return
	}
	s.adoptOperation(g, caller.SourceOperationID, caller.PrincipalID, g.body.Original.ConversationID, revision, at)
}

// AdoptDeliveredGoal puts a running operation that began under no goal under
// the active goal whose wake was delivered into it: the wake starts no turn of
// its own, so that operation's boundary decides the goal's next step.
func (s *Store) AdoptDeliveredGoal(goalID, operation, conversation seam.OpaqueID) error {
	if _, held := s.ops.snapshot(operation); held {
		return nil
	}
	defer s.lockGoal(goalID, "adopt_delivered_goal")()
	g, err := s.loadForUpdate(goalID)
	if err != nil || g.body.State != seam.GoalActive {
		return err
	}
	s.adoptOperation(g, operation, g.body.PrincipalID, conversation, g.revision(), time.Now().UTC())
	return nil
}

func (s *Store) adoptOperation(g *goal, op, principal, conversation seam.OpaqueID, revision uint64, at time.Time) {
	sel, ok := s.ops.selection(op)
	skip := ""
	switch {
	case !ok:
		skip = "operation_has_no_selection"
	case sel.Reason != "no_active_goal" || sel.WorkRole != "primary":
		skip = "operation_selected_" + sel.Reason
	case sel.PrincipalID != principal || sel.StandingAgentID != g.body.StandingAgentID || sel.ConversationID != conversation:
		skip = "operation_target_differs"
	}
	if skip != "" {
		s.logEvent("goal left an operation unadopted", "goal_id", g.id(), "goal_revision", revision, "operation_id", op, "reason", skip)
		return
	}
	snapshot := seam.GoalExecutionSnapshot{OperationID: op, GoalID: g.id(), GoalRevision: revision, PrincipalID: sel.PrincipalID,
		StandingAgentID: sel.StandingAgentID, ConversationID: sel.ConversationID, WorkRole: "primary", Spec: g.body.Spec, CapturedAt: at}
	s.ops.dropSelection(op)
	s.ops.putSnapshot(snapshot)
	s.ctl.notePrimary(snapshot)
	s.log.Info("goal execution adopted by a running operation", "module", "goals", "receipt", true, "goal_id", g.id(),
		"goal_revision", revision, "operation_id", op, "work_role", snapshot.WorkRole,
		"effect", "work this operation starts from now on is the goal's child work, and its boundary decides the goal's next continuation")
}
