package goals

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jeffpierce/gormlin/internal/jobfiles"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// existingPlanGoal runs under the goal writer lock. It never revives an archived,
// deleted, completed or stopped goal, or reapplies a revised specification.
func (s *Store) existingPlanGoal(command seam.GoalCommand, caller seam.GoalCommandContext) (seam.GoalReceipt, bool, error) {
	origin := caller.PlanOrigin
	if origin.GoalID == "" || origin.ToolCallID == "" || origin.ConversationID != string(caller.SourceConversationID) || caller.Actor != seam.GoalActorOperator || !caller.DirectHumanRequest {
		return seam.GoalReceipt{}, false, fmt.Errorf("goals: invalid host plan origin")
	}
	job, err := s.homes.Jobs.Read(origin.GoalID)
	if jobfiles.IsMissing(err) {
		// A named archived job must not be silently recreated in the active folder.
		_, archived, archiveErr := s.homes.Jobs.ReadRetained(origin.GoalID)
		if archiveErr == nil && archived {
			return seam.GoalReceipt{}, false, fmt.Errorf("plan goal %s is archived; it was not recreated", origin.GoalID)
		}
		if !jobfiles.IsMissing(archiveErr) {
			return seam.GoalReceipt{}, false, archiveErr
		}
		if caller.PlanRecovery {
			return seam.GoalReceipt{}, false, &seam.PlanGoalMissingError{GoalID: origin.GoalID}
		}
		return seam.GoalReceipt{}, false, nil
	}
	if err != nil {
		return seam.GoalReceipt{}, false, err
	}
	g, err := s.decode(context.Background(), job, true)
	if err != nil {
		return seam.GoalReceipt{}, false, err
	}
	if job.Kind != KindGoal || g.body.PlanOrigin == nil || *g.body.PlanOrigin != *origin || g.body.PrincipalID != caller.PrincipalID {
		return seam.GoalReceipt{}, false, fmt.Errorf("plan goal %s does not match the accepted plan identity", origin.GoalID)
	}
	spec := *command.Spec
	normalizeSpecTarget(&spec, caller.PrincipalID)
	if len(g.body.Specs) == 0 || !reflect.DeepEqual(g.body.Specs[0].Spec, spec) {
		return seam.GoalReceipt{}, false, fmt.Errorf("plan goal %s does not match the accepted specification", origin.GoalID)
	}
	if g.body.State == seam.GoalStopped || g.body.State == seam.GoalCompleted {
		return seam.GoalReceipt{}, false, fmt.Errorf("plan goal %s is %s; it was not revived", origin.GoalID, g.body.State)
	}
	for _, receipt := range g.body.Receipts {
		if receipt.Action == seam.GoalCreate {
			receipt.State = g.body.State
			return receipt, true, nil
		}
	}
	return seam.GoalReceipt{}, false, fmt.Errorf("plan goal %s has no creation result", origin.GoalID)
}

// existingPlanStop reuses the actual stop observation for cancellation recovery.
// A later operator resume/pause/revision is never overwritten by an old plan.
func existingPlanStop(g *goal, command seam.GoalCommand) (seam.GoalReceipt, bool, error) {
	for i := len(g.body.Receipts) - 1; i >= 0; i-- {
		r := g.body.Receipts[i]
		if r.Action != seam.GoalStop || r.Reason != command.Reason {
			continue
		}
		if g.body.State != seam.GoalStopped {
			return seam.GoalReceipt{}, false, fmt.Errorf("predecessor %s changed after this plan stopped it; the later state was preserved", g.id())
		}
		for _, later := range g.body.Receipts[i+1:] {
			if later.Action == seam.GoalResume || later.Action == seam.GoalPause || later.Action == seam.GoalRevise {
				return seam.GoalReceipt{}, false, fmt.Errorf("predecessor %s received a later independent change; it was preserved", g.id())
			}
		}
		return r, true, nil
	}
	return seam.GoalReceipt{}, false, nil
}
