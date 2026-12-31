package goals

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// RecoverDAGChildConversation records already-admitted work from a retained
// run even while its goal holds new work. The caller qualified the exact run
// attempt against the saved child assignment.
func (s *Store) RecoverDAGChildConversation(ctx context.Context, conversation seam.OpaqueID, source seam.DAGGoalSource, settled bool) error {
	goalID, origin := source.RunGoalID, source.WorkOriginID
	if conversation == "" || goalID == "" || origin == "" || source.CallerOperationID == "" || source.OperationID == "" {
		return fmt.Errorf("goals: exact retained DAG child provenance required")
	}
	files, err := s.jobs()
	if err != nil {
		return err
	}
	finish, err := files.BeginOwnerOperation(ctx, string(origin))
	if err != nil {
		return err
	}
	defer finish()
	s.cross.link.Lock()
	defer s.cross.link.Unlock()
	link := childRecord{WorkOriginID: origin, GoalRevision: source.RunGoalRevision, ParentOperationID: source.CallerOperationID}
	linked, err := s.checkChildOwner(ctx, goalID, link)
	if err != nil {
		return err
	}
	if linked {
		return s.recordChildConversation(goalID, origin, conversation, "retained_dag_attempt")
	}
	defer s.lockGoal(goalID, "recover_dag_child")()
	g, err := s.loadForUpdate(goalID)
	if isMissingGoal(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ok := g.specAt(link.GoalRevision); !ok || g.body.StandingAgentID != source.ParentStandingAgentID || g.body.PrincipalID != source.PrincipalID {
		return fmt.Errorf("goals: retained run %s disagrees with goal %s provenance", source.RunID, goalID)
	}
	if g.body.State == seam.GoalPaused || goalEnded(g) {
		s.indexChildConversation(conversation, childConversationOwner{goal: goalID, origin: origin})
		return nil
	}
	link.ConversationIDs = []seam.OpaqueID{conversation}
	link.State, link.LinkedAt = "outstanding", time.Now().UTC()
	if settled {
		link.State, link.ObservedAt = "settled", link.LinkedAt
	}
	g.body.Children = append(g.body.Children, link)
	g.trigger = "child_conversation"
	if err := s.save(g); err != nil {
		return err
	}
	s.indexChildConversation(conversation, childConversationOwner{goal: goalID, origin: origin})
	s.logEvent("goal child conversation linked", "receipt", true, "goal_id", goalID, "origin", origin,
		"conversation_id", conversation, "source", "retained_dag_attempt", "run_id", source.RunID, "attempt_id", source.AttemptID)
	return nil
}
