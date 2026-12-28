package message

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// capAgentGoalTier enforces the access mode of a turn under a goal the agent
// set itself: the turn runs at min(the tier the goal was created in, the tier
// the operator's settings resolve now). Widening the conversation's mode later
// never widens the goal; narrowing narrows it. Operator-set goals follow the
// current mode unchanged. The capped tier is the one the normal tool gate
// sees (ExecutionContext.PermissionTier), so a tool it forbids is refused
// there. Called before the operation is queued for dispatch, and again when a
// policy-parked operation is restored from its durable acceptance.
func capAgentGoalTier(op *opState, snapshot seam.GoalExecutionSnapshot, log *slog.Logger) {
	if op == nil {
		return
	}
	authority := agentGoalAuthority(snapshot)
	set, capped := agentGoalTier(&snapshot)
	if !capped {
		return
	}
	current := op.permissionTier.Tier
	decision := "within"
	if tierRank(current) > tierRank(set) {
		decision = "capped"
		op.permissionTier.Tier = set
	}
	attrs := []any{"receipt", true, "decision_point", "agent_goal_tier", "operation_id", op.operationID, "goal_id", snapshot.GoalID,
		"goal_revision", snapshot.GoalRevision, "work_role", snapshot.WorkRole, "set_by_agent", authority.StandingAgentID,
		"goal_set_tier", authority.PermissionTier, "current_tier", current, "turn_tier", op.permissionTier.Tier,
		"turn_tier_source", op.permissionTier.Source, "decision", decision}
	if log == nil {
		return
	}
	if decision == "capped" {
		log.Info("message: agent-set goal turn access mode", append(attrs, "effect", "this turn runs at the tier the agent's goal was created in; tools that tier forbids are refused by the tier gate")...)
		return
	}
	log.Debug("message: agent-set goal turn access mode", attrs...)
}

// agentGoalAuthority is who set the goal, when an agent did. A snapshot
// persisted before AgentAuthority existed still carries the agent's create as
// its activation receipt.
func agentGoalAuthority(snapshot seam.GoalExecutionSnapshot) *seam.GoalAgentAuthority {
	if snapshot.AgentAuthority != nil {
		return snapshot.AgentAuthority
	}
	if r := snapshot.ActivationReceipt; r != nil && r.Action == seam.GoalCreate {
		return r.AgentAuthority
	}
	return nil
}

// agentGoalTier is the tier an agent-set goal was created in, the most its
// turns may have.
func agentGoalTier(snapshot *seam.GoalExecutionSnapshot) (seam.PermissionTier, bool) {
	if snapshot == nil {
		return "", false
	}
	authority := agentGoalAuthority(*snapshot)
	if authority == nil {
		return "", false
	}
	if !authority.PermissionTier.Valid() {
		// The create was validated, so this is a damaged record: fail closed.
		return seam.PermissionTierPlan, true
	}
	return authority.PermissionTier, true
}

func tierRank(t seam.PermissionTier) int {
	switch t {
	case seam.PermissionTierPlan:
		return 1
	case seam.PermissionTierProject:
		return 2
	case seam.PermissionTierFull:
		return 3
	}
	return 0
}
