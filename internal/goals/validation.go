package goals

import (
	"encoding/json"
	"math/big"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func validateCommand(c seam.GoalCommand, caller seam.GoalCommandContext) error {
	if c.SchemaVersion != seam.SchemaGoalsApply || c.CommandID == "" {
		return refuse(seam.CodeJobInvalid, "goals: schema and command id are required")
	}
	if caller.Actor != seam.GoalActorOperator && caller.Actor != seam.GoalActorPrimaryAgent {
		return refuse(seam.CodeJobInvalid, "goals: host actor is invalid")
	}
	// The goal id names which goal; the revision a caller saw is only recorded on the receipt, never required
	// or compared (commands apply to the latest state).
	if c.Action != seam.GoalCreate && c.GoalID == "" {
		return refuse(seam.CodeJobInvalid, "goals: mutation needs the exact goal id")
	}
	if c.Action == seam.GoalCreate && caller.Actor != seam.GoalActorOperator && !caller.DirectHumanRequest && !agentSetCreate(c, caller) {
		return refuse(seam.CodeJobInvalid, "goals: this command requires direct human intent")
	}
	if caller.Actor == seam.GoalActorPrimaryAgent && isLifecycleControl(c.Action) && caller.StandingAgentID == "" {
		return refuse(seam.CodeJobInvalid, "goals: an agent's pause, stop or resume needs the agent's own identity")
	}
	if c.Action == seam.GoalMove && caller.Actor != seam.GoalActorOperator && !caller.DirectHumanRequest {
		return refuse(seam.CodeJobInvalid, "goals: moving a goal to another chat needs the operator's request in the current message")
	}
	return nil
}

// agentSetCreate is a create the agent goal tool checked against the agent's
// own role and access mode (tools/goals agentGoalAuthority). A standing agent
// may set its own goal that way without a human request in the turn; pause,
// resume and stop still need one.
func agentSetCreate(c seam.GoalCommand, caller seam.GoalCommandContext) bool {
	a := caller.AgentAuthority
	return c.Action == seam.GoalCreate && caller.Actor == seam.GoalActorPrimaryAgent && a != nil &&
		a.StandingAgentID != "" && a.PermissionTier.Valid() && a.PermissionTier != seam.PermissionTierPlan
}

func validatePayload(c seam.GoalCommand) error {
	switch c.Action {
	case seam.GoalCreate, seam.GoalRevise:
		if c.Spec == nil || c.Progress != nil || c.Blocker != nil || c.Completion != nil {
			return refuse(seam.CodeJobInvalid, "goals: create/revise accepts only a complete specification")
		}
	case seam.GoalProgressAction:
		if c.Progress == nil || c.Spec != nil || c.Blocker != nil || c.Completion != nil {
			return refuse(seam.CodeJobInvalid, "goals: progress accepts only progress content")
		}
	case seam.GoalBlockAction:
		if c.Blocker == nil || c.Spec != nil || c.Progress != nil || c.Completion != nil {
			return refuse(seam.CodeJobInvalid, "goals: block accepts only a blocker")
		}
	case seam.GoalComplete:
		if c.Completion == nil || c.Spec != nil || c.Progress != nil || c.Blocker != nil {
			return refuse(seam.CodeJobInvalid, "goals: complete accepts only a result summary")
		}
	case seam.GoalPause, seam.GoalStop, seam.GoalResume:
		if c.Spec != nil || c.Progress != nil || c.Blocker != nil || c.Completion != nil || c.MoveTo != "" {
			return refuse(seam.CodeJobInvalid, "goals: lifecycle action does not accept narrative payload")
		}
	case seam.GoalMove:
		if c.MoveTo == "" || c.Spec != nil || c.Progress != nil || c.Blocker != nil || c.Completion != nil {
			return refuse(seam.CodeJobInvalid, "goals: move needs the conversation to move the goal to, and nothing else")
		}
	default:
		return refuse(seam.CodeJobInvalid, "goals: unsupported command action %q", c.Action)
	}
	return nil
}

func normalizeSpecTarget(spec *seam.GoalSpec, principal seam.OpaqueID) {
	normalizeSpecContent(spec)
	spec.Target.PrincipalID = principal
	spec.Target.Current = spec.Target.Original
	spec.Target.SuccessorLinks = []seam.GoalTargetSuccessor{}
	spec.Target.ChainState = "original"
	spec.Target.ChainReason = ""
}

// validateSpec checks a goal specification. kept are the budgets the goal already
// holds: a retired spend basis stays valid on a budget that already had it, and
// is refused on any new budget.
func validateSpec(spec seam.GoalSpec, principal seam.OpaqueID, kept []seam.GoalBudget) error {
	if strings.TrimSpace(spec.Objective) == "" || spec.Target.StandingAgentID == "" {
		return refuse(seam.CodeJobInvalid, "goals: objective and exact standing-agent target are required")
	}
	if spec.Target.Original.ConversationID == "" || spec.Target.Original.StandingAgentID != spec.Target.StandingAgentID {
		return refuse(seam.CodeJobInvalid, "goals: target needs the conversation and its standing agent")
	}
	if err := validateSteps(spec.Steps); err != nil {
		return err
	}
	seen := map[seam.OpaqueID]bool{}
	for _, b := range spec.Budgets {
		if b.BudgetID == "" || seen[b.BudgetID] || strings.TrimSpace(b.Limit) == "" || strings.TrimSpace(b.Unit) == "" {
			return refuse(seam.CodeJobInvalid, "goals: budgets need unique ids, limits, and units")
		}
		limit, ok := new(big.Rat).SetString(b.Limit)
		if !ok || limit.Sign() <= 0 || !decimalText(b.Limit) {
			return refuse(seam.CodeJobInvalid, "goals: budget limit must be a positive decimal")
		}
		switch b.Kind {
		case seam.GoalBudgetElapsed:
			if b.Unit != "seconds" || strings.Contains(b.Limit, ".") {
				return refuse(seam.CodeJobInvalid, "goals: elapsed budget uses whole seconds")
			}
		case seam.GoalBudgetTokens:
			if b.Unit != "tokens" || strings.Contains(b.Limit, ".") {
				return refuse(seam.CodeJobInvalid, "goals: token budget uses whole tokens")
			}
		case seam.GoalBudgetSpend:
			if len(b.Unit) != 3 || !upperASCII(b.Unit) || b.Basis == "" {
				return refuse(seam.CodeJobInvalid, "goals: spend budget needs ISO currency and an explicit cost basis")
			}
			if !seam.GoalBasisSelectable(b.Basis) && !keptBasis(kept, b) {
				return refuse(seam.CodeJobInvalid, "goals: %s", seam.GoalBasisRefusal(string(b.Basis)))
			}
		default:
			return refuse(seam.CodeJobInvalid, "goals: unsupported budget kind")
		}
		seen[b.BudgetID] = true
	}
	return nil
}

func decimalText(value string) bool {
	dot := false
	digits := 0
	for _, r := range value {
		if r == '.' && !dot {
			dot = true
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
		digits++
	}
	return digits > 0
}
func upperASCII(value string) bool {
	for _, r := range value {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func applyState(c seam.GoalCommand, state seam.GoalState, blocker string) (seam.GoalState, string, error) {
	switch c.Action {
	case seam.GoalRevise:
		if state == seam.GoalCompleted {
			return state, blocker, refuse(seam.CodeJobConflict, "goals: start a new goal to reopen completed work")
		}
		return state, blocker, nil
	case seam.GoalProgressAction:
		// Already admitted work may report after an operator pauses or stops it.
		return state, blocker, nil
	case seam.GoalBlockAction:
		// The cause is the one sentence the goal's owner reads; a kind and what
		// the blocker needs are optional.
		if c.Blocker == nil || c.Blocker.Cause == "" {
			return state, blocker, refuse(seam.CodeJobInvalid, "goals: block action needs a cause")
		}
		raw, _ := json.Marshal(c.Blocker)
		if state != seam.GoalActive && state != seam.GoalBlocked {
			return state, blocker, nil
		}
		return seam.GoalBlocked, string(raw), nil
	case seam.GoalComplete:
		if state == seam.GoalStopped || state == seam.GoalPaused {
			return state, blocker, nil
		}
		return seam.GoalCompleted, "", nil
	case seam.GoalPause:
		if state == seam.GoalCompleted || state == seam.GoalStopped {
			return state, blocker, nil
		}
		return seam.GoalPaused, blocker, nil
	case seam.GoalStop:
		if state == seam.GoalCompleted {
			return state, blocker, nil
		}
		return seam.GoalStopped, "", nil
	case seam.GoalResume:
		if state == seam.GoalStopped {
			// A stopped goal is final (project lead ruling 2026-11-22): start a new goal to continue the work.
			return state, blocker, refuse(seam.CodeJobConflict, "goals: a stopped goal is final and cannot be resumed; reopen it as a new goal")
		}
		if state != seam.GoalActive && state != seam.GoalPaused && state != seam.GoalBlocked && state != seam.GoalBudgetExhausted {
			return state, blocker, refuse(seam.CodeJobConflict, "goals: goal is not resumable from state %q", state)
		}
		return seam.GoalActive, "", nil
	case seam.GoalMove:
		if state == seam.GoalCompleted || state == seam.GoalStopped {
			return state, blocker, refuse(seam.CodeJobConflict, "goals: a %s goal is finished and cannot be moved; reopen it as a new goal in that chat", state)
		}
		return state, blocker, nil
	default:
		return state, blocker, refuse(seam.CodeJobInvalid, "goals: unsupported command action %q", c.Action)
	}
}

// keptBasis reports whether the goal already holds this exact budget with this
// basis, so revising it does not lose a retired basis it already read.
func keptBasis(kept []seam.GoalBudget, b seam.GoalBudget) bool {
	for _, k := range kept {
		if k.BudgetID == b.BudgetID && k.Basis == b.Basis {
			return true
		}
	}
	return false
}
