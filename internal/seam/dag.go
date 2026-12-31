package seam

import "context"

const (
	DAGQuerySchema                = "gormlin.dag.query.v1"
	DAGCreateSchema               = "gormlin.dag.create.v1"
	DAGControlSchema              = "gormlin.dag.control.v1"
	DAGSnapshotSchema             = "gormlin.dag.snapshot.v1"
	DAGMutationSchema             = "gormlin.dag.mutation.v1"
	CodeDAGConflict          Code = "ERR-DAG-CONFLICT"
	CodeDAGInvalid           Code = "ERR-DAG-INVALID"
	CodeDAGHeld              Code = "ERR-DAG-HELD"
	CodeDAGCreateUnconfirmed Code = "ERR-DAG-CREATE-UNCONFIRMED"
)

type DAGTaskSpec struct {
	Key             string                `json:"key"`
	Title           string                `json:"title"`
	StandingAgentID OpaqueID              `json:"standing_agent_id"`
	ModelBindingID  OpaqueID              `json:"model_binding_id,omitempty"`
	RouteModel      *RouteModelCoordinate `json:"route_model,omitempty"`
	Instructions    string                `json:"instructions"`
	DependsOn       []string              `json:"depends_on"`
	// Effort is the native effort/thinking token for this task's worker; empty
	// inherits the agent and Admin defaults.
	Effort string `json:"effort,omitempty"`
	// Reviews is the key of the task this task reviews; it must also be in
	// DependsOn. The reviewer ends with a verdict (dag log_verdict) and a reject
	// sends the reviewed task to a new attempt one level up, or holds it.
	Reviews string `json:"reviews,omitempty"`
	// MaxTurns caps the turns of one attempt, the first included.
	// Zero is no cap.
	MaxTurns int `json:"max_turns,omitempty"`
}
type DAGDefinition struct {
	Title string        `json:"title"`
	Tasks []DAGTaskSpec `json:"tasks"`
}
type DAGCreateCommand struct {
	AttachmentCoordinate
	// Agent is supplied by the accepted host tool, never decoded from GUI JSON.
	Agent                  *DAGAgentSubmission    `json:"-"`
	OperatorGrant          *OperatorGrantSnapshot `json:"-"`
	CommandID              OpaqueID               `json:"command_id"`
	ExpectedHeadID         OpaqueID               `json:"expected_head_id"`
	ExpectedGeneration     int                    `json:"expected_generation"`
	ExpectedConfigRevision uint64                 `json:"expected_config_revision,omitempty"`
	ParentBindingID        OpaqueID               `json:"parent_binding_id,omitempty"`
	ParentRouteModel       *RouteModelCoordinate  `json:"parent_route_model,omitempty"`
	Definition             DAGDefinition          `json:"definition"`
}

// DAGAgentSubmission retains the exact accepted caller while route generations
// are refreshed by the host.
type DAGAgentSubmission struct {
	Actor LiveControlActor `json:"actor"`
}

type DAGTaskCommand struct {
	Recovery  *WorkerRecoveryInvocation `json:"-"`
	Actor     *LiveControlActor         `json:"-"` // host-stamped tool caller
	Endpoint  SurfaceEndpoint           `json:"-"`
	CommandID OpaqueID                  `json:"command_id"`
	Action    DAGTaskAction             `json:"action"`
	RunID     OpaqueID                  `json:"run_id"`
	TaskID    OpaqueID                  `json:"task_id"`
	// ExpectedAttemptID is an optional hint of the attempt the caller was looking at. The host acts on the task's
	// current attempt and logs when the hint differs.
	ExpectedAttemptID OpaqueID `json:"expected_attempt_id,omitempty"`
	// RetryChoice names one of the task's review_hold.retry_choices (retry_at only).
	RetryChoice string `json:"retry_choice,omitempty"`
	// Reason is the ruler's own reason for a review-hold ruling (accept_anyway,
	// retry_at, cancel_task): optional from the operator and from an agent; cut at 4096 bytes.
	Reason string `json:"reason,omitempty"`
	// FromAgent marks a command the dag tool issued for an agent; a review-hold
	// ruling or retry from it is accepted only from an agent that may rule on the run (the one that started it, or one above it in the spawn chain up to Prime). Set by the host, never decoded.
	FromAgent bool `json:"-"`
}

// PlainRetry applies to the current attempt and can be saved before execution is ready.
func (c DAGTaskCommand) PlainRetry() bool {
	return c.Action == DAGActionRetry && c.Recovery == nil
}

// RetainedReviewRuling resolves a review hold without admitting a new attempt.
func (c DAGTaskCommand) RetainedReviewRuling() bool {
	return c.Action == DAGActionAcceptAnyway || c.Action == DAGActionCancelTask ||
		c.Action == DAGActionRetryAt
}

type DAGQuery struct {
	// SessionOnly serves live holds and task announcements without opening history.
	SessionOnly         bool            `json:"session_only,omitempty"`
	HoldsAfterSequence  int64           `json:"holds_after_sequence,omitempty"`
	HoldLimit           int             `json:"hold_limit,omitempty"`
	IncludeSettledHolds bool            `json:"include_settled_holds,omitempty"`
	Endpoint            SurfaceEndpoint `json:"-"`
	RunID               OpaqueID        `json:"run_id,omitempty"`
	BeforeSequence      int64           `json:"before_sequence,omitempty"`
	Limit               int             `json:"limit,omitempty"`
}
type DAGNativeAbandonRetryReceipt struct {
	Recovery                  *WorkerRecoveryInvocation `json:"recovery_actor,omitempty"`
	SourceAttemptID           OpaqueID                  `json:"source_attempt_id"`
	SourceOperationID         OpaqueID                  `json:"source_operation_id"`
	AbandonReceiptID          OpaqueID                  `json:"abandon_receipt_id"`
	AcknowledgeUnknownOutcome bool                      `json:"acknowledge_unknown_outcome"`
}

type DAGMutation struct {
	OrdinaryOrphanRetry *DAGOrdinaryOrphanRetryReceipt `json:"ordinary_orphan_retry,omitempty"`
	NativeAbandonRetry  *DAGNativeAbandonRetryReceipt  `json:"native_abandon_retry,omitempty"`
	SchemaVersion       string                         `json:"schema_version"`
	CommandID           OpaqueID                       `json:"command_id"`
	ReceiptID           OpaqueID                       `json:"receipt_id"`
	RunID               OpaqueID                       `json:"run_id"`
	TaskID              OpaqueID                       `json:"task_id,omitempty"`
	AttemptID           OpaqueID                       `json:"attempt_id,omitempty"`
	Revision            int64                          `json:"revision"`
	Disposition         string                         `json:"disposition"`
	// InheritedModel names the vendor model a spec_submit task runs on when it
	// named no route_model, no model_binding_id and there was no run default: the
	// caller's own model. Empty for every other action and for a run whose tasks
	// all named a model.
	InheritedModel string `json:"inherited_model,omitempty"`
}
type DAGOrdinaryOrphanRetryReceipt struct {
	SourceAttemptID           OpaqueID `json:"source_attempt_id"`
	SourceOperationID         OpaqueID `json:"source_operation_id"`
	OrphanReleaseReceiptID    OpaqueID `json:"orphan_release_receipt_id"`
	AcknowledgeUnknownOutcome bool     `json:"acknowledge_unknown_outcome"`
}
type DAGControl interface {
	QueryDAG(context.Context, DAGQuery) (DAGSnapshot, error)
	CreateDAG(context.Context, DAGCreateCommand) (DAGMutation, error)
	ControlDAG(context.Context, DAGTaskCommand) (DAGMutation, error)
}
