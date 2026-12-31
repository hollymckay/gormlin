package seam

import (
	"context"
	"time"
)

const (
	SchemaGoalsRead  = "gormlin.goals.read.v1"
	SchemaGoalsApply = "gormlin.goals.apply.v1"
)

type GoalState string

const (
	GoalActive          GoalState = "active"
	GoalPaused          GoalState = "paused"
	GoalStopped         GoalState = "stopped"
	GoalBlocked         GoalState = "blocked"
	GoalBudgetExhausted GoalState = "budget_exhausted"
	GoalCompleted       GoalState = "completed"
)

type GoalAction string

const (
	GoalCreate         GoalAction = "create"
	GoalRevise         GoalAction = "revise"
	GoalProgressAction GoalAction = "progress"
	GoalBlockAction    GoalAction = "block"
	GoalComplete       GoalAction = "complete"
	GoalPause          GoalAction = "pause"
	GoalStop           GoalAction = "stop"
	GoalResume         GoalAction = "resume"
	GoalBoundaryAction GoalAction = "boundary_observation"
	// GoalMove attaches the goal to another conversation of the same agent;
	// its turns, wakes and Jobs follow it there.
	GoalMove GoalAction = "move"
)

type GoalActor string

const (
	GoalActorOperator     GoalActor = "operator"
	GoalActorPrimaryAgent GoalActor = "primary_agent"
	GoalActorSystem       GoalActor = "system"
)

// GoalTarget preserves original identity and exposes only committed controlled-
// compaction links. Callers cannot submit successor links as goal authority.
type GoalTarget struct {
	PrincipalID     OpaqueID               `json:"principal_id"`
	StandingAgentID OpaqueID               `json:"standing_agent_id"`
	Original        ConversationCoordinate `json:"original"`
	Current         ConversationCoordinate `json:"current"`
	SuccessorLinks  []GoalTargetSuccessor  `json:"successor_links"`
	ChainState      string                 `json:"chain_state"`
	ChainReason     string                 `json:"chain_reason,omitempty"`
}

type GoalTargetSuccessor struct {
	RolloverCommandID OpaqueID               `json:"rollover_command_id"`
	Predecessor       ConversationCoordinate `json:"predecessor"`
	Successor         ConversationCoordinate `json:"successor"`
	CommittedAt       time.Time              `json:"committed_at"`
}

type GoalSpec struct {
	Objective          string       `json:"objective"`
	CompletionCriteria []string     `json:"completion_criteria"`
	Constraints        []string     `json:"constraints"`
	Permissions        []string     `json:"permissions"`
	Budgets            []GoalBudget `json:"budgets,omitempty"`
	// Steps is the goal's ordered checklist: the one todo list of the
	// conversation. Bounds: MaxGoalSteps steps, MaxGoalStepChars characters each.
	Steps  []GoalStep `json:"steps,omitempty"`
	Target GoalTarget `json:"target"`
}

type GoalCommand struct {
	SchemaVersion string          `json:"schema_version"`
	CommandID     OpaqueID        `json:"command_id"`
	Action        GoalAction      `json:"action"`
	GoalID        OpaqueID        `json:"goal_id,omitempty"`
	GoalRevision  uint64          `json:"goal_revision,omitempty"`
	Spec          *GoalSpec       `json:"spec,omitempty"`
	Progress      *GoalProgress   `json:"progress,omitempty"`
	Blocker       *GoalBlocker    `json:"blocker,omitempty"`
	Completion    *GoalCompletion `json:"completion,omitempty"`
	// Reason says why a stop was issued when the host, not the operator's own
	// click, issued it (a superseding plan). It is kept on the receipt.
	Reason string `json:"reason,omitempty"`
	// MoveTo is the conversation a move attaches the goal to.
	MoveTo OpaqueID `json:"move_to_conversation_id,omitempty"`
}

// GoalCommandContext is created by host ingress; payloads cannot assert it.
// GoalPlanOrigin binds a host-created goal to its accepted conversation plan.
type GoalPlanOrigin struct {
	ConversationID string `json:"conversation_id"`
	ToolCallID     string `json:"tool_call_id"`
	GoalID         string `json:"goal_id"`
}

type GoalCommandContext struct {
	PlanOrigin *GoalPlanOrigin
	// PlanRecovery forbids recreation of a missing previously attempted job.
	PlanRecovery bool

	Actor                GoalActor
	PrincipalID          OpaqueID
	SourceConversationID OpaqueID
	SourceOperationID    OpaqueID
	SourceHumanMessageID OpaqueID
	DirectHumanRequest   bool
	ActiveOperations     []GoalOperationReference
	ChildOriginRefs      []GoalChildOriginReference
	// DeferKickoff is host-set: the caller already delivers the next message to
	// the agent, so create/resume must not queue its own continuation prompt.
	DeferKickoff bool
	// StartupResume records an operator Resume whose continuation owner is still starting.
	StartupResume bool
	// AgentAuthority is host-set by the agent goal tool after it checked a
	// create against the agent's own role and access mode. A primary-agent
	// create with it needs no human request in the turn.
	AgentAuthority *GoalAgentAuthority
	// StandingAgentID is host-set for a primary-agent command: the agent whose turn issued it. A pause,
	// stop or resume may act only on that agent's own goal.
	StandingAgentID OpaqueID
}

type GoalOperationReference struct {
	OperationID  OpaqueID `json:"operation_id"`
	WorkOriginID OpaqueID `json:"work_origin_id,omitempty"`
	Role         string   `json:"role"`
}

type GoalProgress struct {
	Summary      string     `json:"summary"`
	EvidenceRefs []OpaqueID `json:"evidence_refs,omitempty"`
	ReportedAt   time.Time  `json:"reported_at"`
	// StepUpdates sets the status of existing steps by 1-based position.
	StepUpdates []GoalStepUpdate `json:"step_updates,omitempty"`
	// Steps replaces the whole step list. Only the operator or a provider's
	// native plan feed (Source "codex_native") may send it; an agent changes the
	// list through revise.
	Steps  []GoalStep `json:"steps,omitempty"`
	Source string     `json:"source,omitempty"`
}

type GoalCompletion struct {
	Summary      string     `json:"summary"`
	EvidenceRefs []OpaqueID `json:"evidence_refs,omitempty"`
}

type GoalReceipt struct {
	ReceiptID            OpaqueID                   `json:"receipt_id"`
	CommandID            OpaqueID                   `json:"command_id"`
	GoalID               OpaqueID                   `json:"goal_id"`
	Revision             uint64                     `json:"revision"`
	State                GoalState                  `json:"state"`
	Action               GoalAction                 `json:"action"`
	Actor                GoalActor                  `json:"actor"`
	SourceOperation      OpaqueID                   `json:"source_operation_id,omitempty"`
	SourceCommand        OpaqueID                   `json:"source_command_id,omitempty"`
	SourceConversation   OpaqueID                   `json:"source_conversation_id,omitempty"`
	SourceHumanMessage   OpaqueID                   `json:"source_human_message_id,omitempty"`
	ObservedGoalRevision uint64                     `json:"observed_goal_revision"`
	CreatedAt            time.Time                  `json:"created_at"`
	OperationRefs        []GoalOperationReference   `json:"operation_refs,omitempty"`
	ChildOriginRefs      []GoalChildOriginReference `json:"child_origin_refs,omitempty"`
	Cancellation         string                     `json:"cancellation_observation"`
	Completion           *GoalCompletion            `json:"completion,omitempty"`
	Reason               string                     `json:"reason,omitempty"`
	Blocker              *GoalBlocker               `json:"blocker,omitempty"`
	// AgentAuthority is on a create a standing agent made through its goal tool.
	AgentAuthority *GoalAgentAuthority `json:"agent_authority,omitempty"`
	// ActorAgentID names the standing agent behind a primary-agent receipt (a pause, stop or resume
	// made through the goal tool), so a pause records whether the operator or which agent made it.
	ActorAgentID OpaqueID `json:"actor_agent_id,omitempty"`
}

type GoalView struct {
	GoalID   OpaqueID   `json:"goal_id"`
	Revision uint64     `json:"revision"`
	State    GoalState  `json:"state"`
	Spec     GoalSpec   `json:"spec"`
	Target   GoalTarget `json:"target"`
	// CreatedBy names who set the goal; absent when no create receipt is kept.
	CreatedBy          *GoalCreator               `json:"created_by,omitempty"`
	Progress           []GoalProgress             `json:"progress"`
	Blocker            *GoalBlocker               `json:"blocker,omitempty"`
	BudgetObservations []GoalBudgetObservation    `json:"budget_observations"`
	ChildWorkOrigins   []OpaqueID                 `json:"child_work_origins"`
	ChildOriginRefs    []GoalChildOriginReference `json:"child_origin_refs"`
	// Runs are the Jobs runs recorded for this goal, newest first, at most
	// MaxGoalRuns; RunsMore means older ones were left out.
	Runs                       []GoalRunRef                  `json:"runs"`
	RunsMore                   bool                          `json:"runs_more,omitempty"`
	UsageAttemptIDs            []OpaqueID                    `json:"usage_attempt_ids"`
	UnallocatedUsageAttemptIDs []OpaqueID                    `json:"unallocated_usage_attempt_ids"`
	UsageMemberships           []GoalUsageMembership         `json:"usage_memberships"`
	Accounting                 *GoalAccountingView           `json:"accounting,omitempty"`
	CompletionAccounting       []GoalAccountingSnapshot      `json:"completion_accounting"`
	OperationRefs              []GoalOperationReference      `json:"operation_refs"`
	Receipts                   []GoalReceipt                 `json:"receipts"`
	Continuations              []GoalContinuationDecision    `json:"continuations"`
	Cancellations              []GoalCancellationObservation `json:"cancellations"`
	HistoryHasMore             bool                          `json:"history_has_more"`
	// HistoryOmitted means detail was not read; its nil arrays and false
	// HistoryHasMore do not claim an empty or complete history.
	HistoryOmitted bool      `json:"history_omitted,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// GoalChildOriginReference keeps the durable child work identity connected to
// its parent provider operation when that provenance was recorded. Older
// child-origin rows may have no parent operation; the original origin remains
// available in that case.
type GoalChildOriginReference struct {
	WorkOriginID      OpaqueID `json:"work_origin_id"`
	ParentOperationID OpaqueID `json:"parent_operation_id,omitempty"`
	State             string   `json:"state"`
	Cause             string   `json:"cause,omitempty"`
}

type GoalReadProjection string

const (
	GoalReadCurrent GoalReadProjection = "current"
	GoalReadDetail  GoalReadProjection = "detail"
	GoalReadSummary GoalReadProjection = "summary" // Chat indicators: current state without the Jobs list.
)

type GoalReadQuery struct {
	UnfinishedOnly   bool                  `json:"-"` // Saved-chat card only; avoid building the Jobs index.
	GoalID           OpaqueID              `json:"goal_id,omitempty"`
	PrincipalID      OpaqueID              `json:"principal_id"`
	StandingAgentID  OpaqueID              `json:"standing_agent_id"`
	Limit            int                   `json:"limit,omitempty"`
	Cursor           string                `json:"cursor,omitempty"`
	Projection       GoalReadProjection    `json:"projection,omitempty"`
	ConversationID   OpaqueID              `json:"conversation_id,omitempty"`
	ExcludeCompleted bool                  `json:"exclude_completed,omitempty"`
	History          *GoalHistoryReadQuery `json:"history,omitempty"`
}

type GoalReadReply struct {
	Projection    GoalReadProjection `json:"projection"`
	OwnerRevision uint64             `json:"owner_revision"`
	Goals         []GoalView         `json:"goals"`
	NextCursor    string             `json:"next_cursor,omitempty"`
	History       *GoalHistoryPage   `json:"history,omitempty"`
}

type GoalAuthority interface {
	ReadGoal(context.Context, GoalReadQuery) (GoalReadReply, error)
	ApplyGoal(context.Context, GoalCommand, GoalCommandContext) (GoalReceipt, error)
}

// PlanGoalMissingError means creation may have happened, but the exact goal is
// absent. Only an explicit operator recovery may recreate it under the same ID.
type PlanGoalMissingError struct{ GoalID string }

func (e *PlanGoalMissingError) Error() string {
	return "Previously attempted plan goal " + e.GoalID + " is missing. It may never have been saved, or may have been deleted. Explicitly create the missing plan goal to recover it."
}
