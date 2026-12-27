package seam

import "time"

const WorkExecutionSchema = "gormlin.work.execution-enrollment.v1"

type WorkExecutionEnroll struct {
	WorkOriginID           OpaqueID              `json:"work_origin_id"`
	ProducerRevision       int64                 `json:"producer_revision"`
	ExpectedConfigRevision uint64                `json:"expected_config_revision"`
	ParentBinding          *WorkBindingIntent    `json:"parent_binding,omitempty"`
	ParentRouteModel       *RouteModelCoordinate `json:"parent_route_model,omitempty"`
}

type WorkExecutionEnrollment struct {
	SchemaVersion string                 `json:"schema_version"`
	Sequence      int64                  `json:"sequence"`
	Command       WorkExecutionEnroll    `json:"command"`
	Producer      WorkProducerIdentity   `json:"producer"`
	OriginKind    string                 `json:"origin_kind"`
	Target        ConversationCoordinate `json:"target"`
	CreatedAt     time.Time              `json:"created_at"`
}

type WorkExecutionPage struct {
	Entries         []WorkExecutionEnrollment `json:"entries"`
	ThroughSequence int64                     `json:"through_sequence"`
	HasMore         bool                      `json:"has_more"`
}

type WorkExecutionSnapshot struct {
	Stop              *ChildStopReceipt        `json:"stop,omitempty"`
	OperatorStop      *WorkOperatorStopReceipt `json:"operator_stop,omitempty"`
	Enrollment        WorkExecutionEnrollment  `json:"enrollment"`
	CurrentTarget     ConversationCoordinate   `json:"current_target"`
	Active            bool                     `json:"active"`
	Invocation        *WorkInvocation          `json:"invocation,omitempty"`
	RolloverPending   bool                     `json:"rollover_pending,omitempty"`
	RolloverCommandID OpaqueID                 `json:"rollover_command_id,omitempty"`
	Plan              *WorkDispatchCommand     `json:"plan,omitempty"`
	Decision          *WorkAdmissionDecision   `json:"decision,omitempty"`
	Abandoned         *WorkExecutionAbandoned  `json:"abandoned,omitempty"`
	// OpenTurn is set when the origin's newest captured result is a Jobs turn
	// that ended without finishing its task: the origin owes another turn.
	OpenTurn *TaskTurn `json:"open_turn,omitempty"`
}

type WorkExecutionPlanRequest struct {
	WorkOriginID           OpaqueID               `json:"work_origin_id"`
	ProducerRevision       int64                  `json:"producer_revision"`
	PreviousCommandID      OpaqueID               `json:"previous_command_id,omitempty"`
	Target                 ConversationCoordinate `json:"target"`
	ExpectedConfigRevision uint64                 `json:"expected_config_revision"`
	// HostInput asks for the next turn of an open Jobs task: the host's message
	// to the worker, used when no input waits in its conversation.
	HostInput string `json:"host_input,omitempty"`
	// HostInputStays sends HostInput with the input that waits (NextTaskTurn.Answers).
	HostInputStays bool `json:"host_input_stays,omitempty"`
}

type ChildOutcomeSource struct {
	Key    string            `json:"key"`
	Source ChildResultSource `json:"source"`
}

type ChildOutcomeSourcePage struct {
	Sources []ChildOutcomeSource `json:"sources"`
	HasMore bool                 `json:"has_more"`
}

// WorkExecutionAbandoned is the terminal state of enrolled work whose reconcile kept failing: the executor
// stopped retrying it. It is a failure to keep the work moving, never a success, and the child's own outcome
// (if any) is reported separately.
type WorkExecutionAbandoned struct {
	WorkOriginID OpaqueID  `json:"work_origin_id"`
	LastCause    string    `json:"last_cause"`
	Attempts     int       `json:"attempts"`
	FirstFailed  time.Time `json:"first_failed"`
	AbandonedAt  time.Time `json:"abandoned_at"`
}
