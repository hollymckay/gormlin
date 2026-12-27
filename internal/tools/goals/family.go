package goals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

const FamilyName = "goals"

// schema is the tool input schema; the budget basis enum is filled from the one
// list of selectable bases.
var schema = strings.Replace(schemaTemplate, "%BASES%", basisEnumJSON(), 1)

func basisEnumJSON() string {
	names := make([]string, len(seam.GoalSelectableBases))
	for i, b := range seam.GoalSelectableBases {
		names[i] = string(b)
	}
	out, _ := json.Marshal(names)
	return string(out)
}

const schemaTemplate = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["action"],
  "properties": {
    "action": {
      "type": "string",
      "enum": ["read", "create", "revise", "progress", "block", "complete", "pause", "stop", "resume", "tag", "move"],
      "description": "read lists or reads goals; create starts one (no goal_id); tag adds a running job to an active goal (goal_id and job_id); every other action changes one goal and takes goal_id. goal_revision is optional on any of them."
    },
    "goal_id": {
      "type": "string",
      "description": "Required for every action except create: the exact ID from the goal context or a returned goal view."
    },
    "move_to_conversation_id": {"type": "string", "description": "move only: the chat to attach the goal to; omit for this conversation. It must be a chat of the same agent with no other unfinished goal."},
    "job_id": {"type": "string", "description": "tag only: the job_id of a running command job or the run_id of a running Jobs run. The goal then waits for that job and continues on its result, as for work it started itself; stopping the goal cancels it."},
    "goal_revision": {
      "type": "integer",
      "minimum": 1,
      "description": "Optional. The revision you last saw, from the goal context or a returned goal view. It is recorded on the receipt and never required, compared or refused: every command applies to the latest state."
    },
    "objective": {"type": "string", "description": "create/revise only: the goal objective."},
    "completion_criteria": {"type": "array", "items": {"type": "string"}, "description": "create/revise only: completion criteria."},
    "constraints": {"type": "array", "items": {"type": "string"}, "description": "create/revise only: retained constraints, in plain words. Constraints only narrow the work."},
    "permissions": {"type": "array", "items": {"type": "string"}, "description": "create/revise only: permitted tools. On create each entry names a tool subject your role grants and this conversation's access mode allows: a family (\"exec\") or family.action (\"fs.write\", \"palace_memory.save\"). Anything else is refused; put other limits under constraints."},
    "budgets": {
      "type": "array",
      "description": "create/revise only: goal budgets. observed_tokens counts tokens not read from cache (new input, cache writes and output). elapsed_time counts seconds the goal was active while the host ran; paused, blocked or stopped time, sleep and host downtime are not counted. Budgets are checked at each turn boundary against what has been measured so far.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["budget_id", "kind", "limit", "unit"],
        "properties": {
          "budget_id": {"type": "string"},
          "kind": {"type": "string", "enum": ["elapsed_time", "observed_tokens", "spend"]},
          "limit": {"type": "string"},
          "unit": {"type": "string"},
          "basis": {"type": "string", "enum": %BASES%}
        }
      }
    },
    "steps": {
      "type": "array",
      "maxItems": 50,
      "description": "create/revise only: the goal's whole ordered step list, which is this conversation's todo list (at most 50 steps, each text at most 200 characters). To change only the steps, send action revise with just goal_id, goal_revision and steps; the rest of the goal is kept. Replaces the previous list.",
      "items": {"type": "object", "additionalProperties": false, "required": ["text"], "properties": {"text": {"type": "string", "minLength": 1, "maxLength": 200}, "status": {"type": "string", "enum": ["pending", "in_progress", "done"], "description": "Defaults to pending."}}}
    },
    "step_updates": {
      "type": "array",
      "description": "progress only: set the status of existing steps by 1-based position, e.g. [{\"step\":2,\"status\":\"done\"}]. Use with a summary of the observed work. All steps done does not complete the goal; use complete with a result summary.",
      "items": {"type": "object", "additionalProperties": false, "required": ["step", "status"], "properties": {"step": {"type": "integer", "minimum": 1}, "status": {"type": "string", "enum": ["pending", "in_progress", "done"]}}}
    },
    "summary": {"type": "string", "description": "progress/complete only: what was done, or the result."},
    "evidence_refs": {"type": "array", "items": {"type": "string"}, "description": "progress/complete only: references supporting the report (commit, receipt, job id, file). Optional."},
    "blocker_kind": {"type": "string", "description": "block only: the kind of blocker. Optional."},
    "blocker_cause": {"type": "string", "description": "block only: the concrete cause."},
    "blocker_needs": {"type": "string", "description": "block only: what you need from the operator to continue. Optional."},
    "limit": {"type": "integer", "minimum": 1, "maximum": 100, "description": "read only: maximum number of returned goals."},
    "cursor": {"type": "string", "description": "read only: next_cursor from the previous goal-list page (history has its own cursor)."},
    "view": {"type": "string", "enum": ["current", "detail"], "description": "read only: current (default) returns each goal's state, latest progress and budgets. detail with goal_id returns its saved history in pages; without goal_id, a list of goals to pick from."},
    "history": __GOAL_HISTORY_READ_SCHEMA__,
    "scope": {"type": "string", "enum": ["conversation", "agent"], "description": "read only: conversation (default) or agent, which lists this standing agent's goals across conversations."}
  }
}`

type params struct {
	Action       string                     `json:"action"`
	GoalID       seam.OpaqueID              `json:"goal_id"`
	Revision     uint64                     `json:"goal_revision"`
	Objective    string                     `json:"objective"`
	Criteria     []string                   `json:"completion_criteria"`
	Constraints  []string                   `json:"constraints"`
	Permissions  []string                   `json:"permissions"`
	Budgets      []seam.GoalBudget          `json:"budgets"`
	Steps        *[]seam.GoalStep           `json:"steps"`
	StepUpdates  []seam.GoalStepUpdate      `json:"step_updates"`
	Summary      string                     `json:"summary"`
	Evidence     []seam.OpaqueID            `json:"evidence_refs"`
	BlockerKind  string                     `json:"blocker_kind"`
	BlockerCause string                     `json:"blocker_cause"`
	BlockerNeeds string                     `json:"blocker_needs"`
	Limit        int                        `json:"limit"`
	Cursor       string                     `json:"cursor"`
	View         seam.GoalReadProjection    `json:"view"`
	Scope        string                     `json:"scope"`
	History      *seam.GoalHistoryReadQuery `json:"history"`
	JobID        seam.OpaqueID              `json:"job_id"`
	MoveTo       seam.OpaqueID              `json:"move_to_conversation_id"`
}

func Definition() tools.ToolDefinition {
	return tools.ToolDefinition{Name: FamilyName, InputSchema: goalReadSchema(), Description: "Manage this conversation's goal: a persistent objective with steps, budgets and a status. " +
		"On your own judgment you may create one (one at a time, from an interactive turn of this conversation, not from a wake, a spawned child or a Jobs task; in Plan mode a goal starts from an approved plan instead), report progress, block it and complete it. " +
		"A goal grants nothing new: permissions may name only tools your role grants and this access mode allows, and its turns run with your role. An agent-set goal runs at the access mode it was created in, or narrower. " +
		"You may pause or stop your own goal, and resume a pause you made yourself. Resuming a pause the operator made, resuming a blocked or budget-exhausted goal, and revising anything other than steps need a clear request from the operator in the current input. The operator can pause, resume or stop any goal, and a stopped goal stays stopped (stop cancels the goal's running work at once). " +
		"A saved Resume succeeds when a continuation is already running or is waiting to continue. If a saved command's follow-up needs attention, the receipt includes follow_up_failure with the cause. Read the goal for its current state. " +
		"Create omits goal_id. Every other action takes the exact goal_id from the goal context or a returned goal view; read only if you don't have it. goal_revision is optional and only recorded: commands apply to the latest state in order. " +
		"progress takes a summary, optional step_updates and evidence_refs; block takes blocker_cause (the sentence the goal's owner reads), with blocker_kind and blocker_needs optional; complete takes a result summary, with evidence_refs optional. tag (goal_id, job_id) adds an already-running command job or Jobs run to the goal. move (goal_id, optional move_to_conversation_id, default this conversation) attaches the goal to another chat of the same agent when the operator asks in the current input; an active goal continues there, the same way Resume works. " +
		"read returns this conversation's goals. For saved history use view=detail with goal_id and follow history.next_cursor (passed as history.cursor) until complete; the outer next_cursor pages the goal list. A large record arrives as JSON fragments with offsets and a SHA-256; if record_changed is true, drop the earlier fragments and restart at offset 0."}
}

func Register(registry *tools.Registry) {
	if registry != nil {
		registry.MustMountFamily(tools.JobsFamily, tools.Member{Prefix: "goal_", Def: Definition(), Handler: handlerWith(registry.Definitions)})
	}
}

// Handler is the goal tool without a registry: an agent create that names
// permissions is refused, because they cannot be checked against tools.
func Handler() tools.RichHandler { return handlerWith(nil) }

// handlerWith reads the registry's tool definitions (defs) to check an
// agent-set goal's permissions against real tool subjects.
func handlerWith(defs func() []tools.ToolDefinition) tools.RichHandler {
	return func(ctx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		exec := tools.ExecutionContextFrom(ctx)
		if exec.GoalAuthority == nil || exec.AcceptedOrigin == nil {
			return tools.ToolResult{}, errors.New("goal authority or host conversation context is unavailable")
		}
		var p params
		if len(call.Arguments) > 64<<10 {
			return tools.ToolResult{}, errors.New("goal arguments exceed bound")
		}
		dec := json.NewDecoder(bytes.NewReader(call.Arguments))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return tools.ToolResult{}, errors.New("invalid goal arguments")
		}
		if dec.Decode(&struct{}{}) != io.EOF {
			return tools.ToolResult{}, errors.New("trailing goal arguments")
		}
		principal := exec.AcceptedOrigin.Endpoint.PrincipalID
		var out any
		var err error
		if p.Action == "tag" {
			out, err = tagJob(ctx, exec, call, principal, p)
		} else if p.Action == "read" {
			limit := p.Limit
			if limit == 0 {
				limit = 25
			}
			query, queryErr := readQuery(exec, principal, p, limit)
			if queryErr != nil {
				return tools.ToolResult{}, queryErr
			}
			out, err = exec.GoalAuthority.ReadGoal(ctx, query)
		} else {
			command, caller, buildErr := buildCommand(exec, call.ID, principal, p)
			if buildErr != nil {
				return tools.ToolResult{}, buildErr
			}
			if buildErr = agentReportComplete(exec, p); buildErr != nil {
				return tools.ToolResult{}, buildErr
			}
			if command.Action == seam.GoalCreate {
				if tools.HasGrantedPrimaryAuthority(ctx) {
					exec.Admitted = tools.AdmitEverything(string(exec.StandingAgentID))
				}
				if caller.AgentAuthority, buildErr = agentGoalAuthority(exec, defs, p); buildErr != nil {
					return tools.ToolResult{}, buildErr
				}
			}
			if p.Action == "revise" {
				if buildErr = reviseFromSaved(ctx, exec, principal, p, &command); buildErr != nil {
					return tools.ToolResult{}, buildErr
				}
			}
			receipt, applyErr := exec.GoalAuthority.ApplyGoal(ctx, command, caller)
			out, err = seam.NewGoalCommandOutcome(receipt, applyErr), applyErr
			if receipt.ReceiptID != "" {
				err = nil
			}
		}
		if err != nil {
			return tools.ToolResult{}, err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return tools.ToolResult{}, err
		}
		if len(raw) > 128<<10 {
			return tools.ToolResult{}, errors.New("goal response exceeds bounded read size")
		}
		return tools.TextResult(string(raw)), nil
	}
}

func buildCommand(exec tools.ExecutionContext, callID string, principal seam.OpaqueID, p params) (seam.GoalCommand, seam.GoalCommandContext, error) {
	actions := map[string]seam.GoalAction{"create": seam.GoalCreate, "revise": seam.GoalRevise, "progress": seam.GoalProgressAction, "block": seam.GoalBlockAction, "complete": seam.GoalComplete, "pause": seam.GoalPause, "stop": seam.GoalStop, "resume": seam.GoalResume, "move": seam.GoalMove}
	action, ok := actions[p.Action]
	if !ok {
		return seam.GoalCommand{}, seam.GoalCommandContext{}, errors.New("unknown goal action")
	}
	commandRaw, _ := json.Marshal([]string{"goal-command-v1", string(exec.OperationID), callID})
	sum := sha256.Sum256(commandRaw)
	command := seam.GoalCommand{SchemaVersion: seam.SchemaGoalsApply, CommandID: seam.OpaqueID(hex.EncodeToString(sum[:])), Action: action, GoalID: p.GoalID, GoalRevision: p.Revision}
	if action == seam.GoalCreate || action == seam.GoalRevise {
		if exec.ConversationTarget.ConversationID == "" {
			return command, seam.GoalCommandContext{}, errors.New("exact accepted conversation target is unavailable")
		}
		var steps []seam.GoalStep
		if p.Steps != nil {
			steps = append(steps, *p.Steps...)
		}
		command.Spec = &seam.GoalSpec{Steps: steps, Objective: p.Objective, CompletionCriteria: append([]string(nil), p.Criteria...), Constraints: append([]string(nil), p.Constraints...), Permissions: append([]string(nil), p.Permissions...), Budgets: append([]seam.GoalBudget(nil), p.Budgets...), Target: seam.GoalTarget{StandingAgentID: exec.StandingAgentID, Original: exec.ConversationTarget}}
	}
	switch action {
	case seam.GoalProgressAction:
		command.Progress = &seam.GoalProgress{StepUpdates: append([]seam.GoalStepUpdate(nil), p.StepUpdates...), Summary: p.Summary, EvidenceRefs: append([]seam.OpaqueID(nil), p.Evidence...), ReportedAt: time.Now().UTC()}
	case seam.GoalBlockAction:
		command.Blocker = &seam.GoalBlocker{Kind: p.BlockerKind, Cause: p.BlockerCause, Needs: p.BlockerNeeds}
	case seam.GoalComplete:
		command.Completion = &seam.GoalCompletion{Summary: p.Summary, EvidenceRefs: append([]seam.OpaqueID(nil), p.Evidence...)}
	case seam.GoalMove:
		command.MoveTo = p.MoveTo
		if command.MoveTo == "" {
			command.MoveTo = exec.ConversationTarget.ConversationID
		}
	}
	humanSource := exec.HumanSourceMessageID
	if exec.LatestHumanInput != nil {
		if latest := exec.LatestHumanInput(); latest != "" {
			humanSource = latest
		}
	}
	caller := seam.GoalCommandContext{Actor: seam.GoalActorPrimaryAgent, PrincipalID: principal, SourceConversationID: exec.ConversationTarget.ConversationID, SourceOperationID: exec.OperationID,
		SourceHumanMessageID: humanSource, DirectHumanRequest: humanSource != "", StandingAgentID: exec.StandingAgentID}
	if exec.GoalExecution != nil && exec.GoalExecution.WorkRole == "delegated" {
		caller.Actor = seam.GoalActorPrimaryAgent
	}
	if strings.TrimSpace(p.Action) == "" {
		return command, caller, errors.New("goal action is required")
	}
	return command, caller, nil
}
