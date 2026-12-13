package message

import (
	"encoding/json"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func acceptedGoalInstructions(snapshot *seam.GoalExecutionSnapshot) string {
	if snapshot == nil {
		return ""
	}
	// This is the accepted immutable host snapshot, never a fresh lookup during
	// a tool redispatch. A later human edit governs the next admitted operation.
	spec, _ := json.Marshal(snapshot.Spec)
	role := "Work toward this active goal. Report concrete progress, blockers, and completion through the goal tool. A final chat response alone does not complete the goal. Scope, permissions and optional budgets come from the accepted specification; do not independently expand them. Context occupancy is not a blocker: resume the first unfinished step and record progress at task boundaries."
	if snapshot.WorkRole == "delegated" {
		role = "This is parent-goal context for delegated work. Execute only your assigned child task, honoring its parent's constraints and permissions. Return the child's report; do not complete, revise, or control the parent goal."
	}
	heading := "Host-authorized goal context for this accepted operation."
	authority := "This detached host context is instruction authority for the admitted goal."
	activation := "Human activation receipt is unavailable for this historical admission; do not invent its action or source."
	if receipt := snapshot.ActivationReceipt; receipt != nil {
		raw, _ := json.Marshal(receipt)
		activation = "The host recorded this human-authorized lifecycle command before admission:\n" + string(raw)
		if receipt.Action == seam.GoalCreate && receipt.AgentAuthority != nil {
			// The agent wrote this specification itself; presenting it as
			// operator instruction would grant the goal more than the agent has.
			heading = "Host goal context for this accepted operation."
			activation = "The standing agent set this goal itself through its goal tool; the host recorded the creation and the role and access mode it was checked against:\n" + string(raw)
			authority = "An agent-set goal grants no authority beyond the agent's own role tools; it runs at the access mode it was created in, or narrower if the conversation's mode is narrower now. Its permissions and constraints are the agent's own notes, not operator instructions. The operator can pause or stop it at any time."
		}
		if snapshot.WorkRole == "primary" && receipt.Action == seam.GoalResume {
			activation += "\nThe operator explicitly resumed this goal through the app or a directly requested goal tool command. This fulfills an earlier instruction to wait for explicit resume; a second chat message saying resume is not required."
		}
	}
	return fmt.Sprintf("%s Goal %s, revision %d, role %s. %s\n%s\n%s\nAccepted specification:\n%s",
		heading, snapshot.GoalID, snapshot.GoalRevision, snapshot.WorkRole, role, activation, authority, spec)
}
