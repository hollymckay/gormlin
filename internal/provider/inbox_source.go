package provider

import (
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// HostContextInstructions combines detached host policy for the provider's
// system/developer channel, separately from chat content.
func HostContextInstructions(req seam.DispatchRequest) string {
	if req.Purpose == seam.PurposeMCPSampling {
		// A server's sampling request carries its own system prompt only:
		// nothing of the conversation, the agent or the host's policy.
		return strings.TrimSpace(req.ContextPreparationInstructions)
	}
	preparation, media := "", req.OutputMediaInstructions
	if req.Purpose == "context_compaction" {
		preparation, media = req.ContextPreparationInstructions, ""
	}
	control := ""
	if len(req.HostGoalControlEvents) > 0 || hasHostGoalControlHistory(req.HostGoalControlHistory) {
		control = HostGoalControlInstructions()
	}
	return strings.TrimSpace(strings.Join([]string{preparation, contextPreparationNoEffectInstructions(req), contextCheckpointInstructions(req), PermissionTierInstructions(req.PermissionTier), control,
		req.GoalInstructions, RelatedGoalContextInstructions(req.RelatedGoalContext), media, req.SkillsIndex}, "\n\n"))
}

// PermissionTierInstructions states the host-tool boundary without implying
// operating-system isolation. It rides the same provider context channel as
// output-media policy, once for each turn. Full (the default) has no fence to
// describe, so it adds nothing and full-tier requests stay byte-identical to
// requests made before tiers existed.
func PermissionTierInstructions(resolved seam.ResolvedPermissionTier) string {
	switch resolved.Tier {
	case seam.PermissionTierPlan:
		return "Permission tier: plan. Gormlin host tools may read; they refuse edits, commands, and other external actions. This gates host tools and is not OS isolation. " + planModeDAGGuidance
	case seam.PermissionTierProject:
		return "Permission tier: project. Gormlin file tools may write only inside this conversation's workspace and protected paths are refused. Commands run with your full account privileges; project does not fence what a command can do. This gates host tools and is not OS isolation."
	default:
		return ""
	}
}

func hasHostGoalControlHistory(history map[seam.OpaqueID][]seam.GoalControlEvent) bool {
	for _, events := range history {
		if len(events) > 0 {
			return true
		}
	}
	return false
}

// HostGoalControlInstructions separates lifecycle actions verified by the
// host from instructions authored in chat.
func HostGoalControlInstructions() string {
	return `A GORMLIN_HOST_CONTROL block is host-verified lifecycle metadata, separate from chat content. Its current_operation scope identifies the lifecycle events for this admitted turn. A goal_created, goal_resumed, or goal_revised event with command_receipt records the actual lifecycle action. In particular, a current goal_resumed event fulfills a prior instruction to wait for explicit Resume, including GUI Resume, without requiring a second chat message. Follow the active accepted goal within its existing scope. goal_progressed is a progress fact, and automatic_continuation continues the active goal. historical_operation blocks preserve what happened on that earlier turn and are not new lifecycle commands.`
}
