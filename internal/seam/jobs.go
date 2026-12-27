package seam

import "time"

const (
	CodeJobMissing  Code = "ERR-JOB-MISSING"
	CodeJobConflict Code = "ERR-JOB-CONFLICT"
	CodeJobCapacity Code = "ERR-JOB-CAPACITY"

	// CodeGoalActiveExists refuses an agent goal create for a conversation that
	// already has a goal that is not completed or stopped.
	CodeGoalActiveExists Code = "ERR-GOAL-ACTIVE-EXISTS"
	CodeJobInvalid       Code = "ERR-JOB-INVALID"
	CodeJobDenied        Code = "ERR-JOB-DENIED"

	// CodeJobDetachNotApplied means the move never reached the writer.
	// No command was recorded, so the same command ID can be tried again.
	CodeJobDetachNotApplied Code = "ERR-JOB-DETACH-NOT-APPLIED"
)

type JobState string
type JobOutcome string

const (
	JobAccepted JobState = "accepted"
	JobStarting JobState = "starting"
	JobRunning  JobState = "running"
	JobTerminal JobState = "terminal"

	JobSucceeded   JobOutcome = "succeeded"
	JobFailed      JobOutcome = "failed"
	JobCancelled   JobOutcome = "cancelled"
	JobInterrupted JobOutcome = "interrupted"
)

type JobTarget struct {
	JobID        OpaqueID `json:"job_id"`
	JobAttemptID OpaqueID `json:"job_attempt_id"`
}

// JobUpstream is provenance supplied by an upstream authority. Command jobs
// never mint or reinterpret DAG run/task/attempt or child invocation identities.
type JobUpstream struct {
	WorkOriginID      OpaqueID `json:"work_origin_id,omitempty"`
	ChildInvocationID OpaqueID `json:"child_invocation_id,omitempty"`
	RunID             OpaqueID `json:"run_id,omitempty"`
	TaskID            OpaqueID `json:"task_id,omitempty"`
	AttemptID         OpaqueID `json:"attempt_id,omitempty"`
}

// JobProducer is host-stamped accepted provenance, not decoded tool/page input.
// The operation may finish or its view detach without revoking the job lifetime.
type JobProducer struct {
	PrincipalID     OpaqueID        `json:"principal_id"`
	HostID          OpaqueID        `json:"host_id"`
	Kind            string          `json:"kind"`
	ConversationID  OpaqueID        `json:"conversation_id"`
	StandingAgentID OpaqueID        `json:"standing_agent_id"`
	OperationID     OpaqueID        `json:"operation_id"`
	UsageAttemptID  OpaqueID        `json:"usage_attempt_id,omitempty"`
	ToolCallID      OpaqueID        `json:"tool_call_id"`
	ConfigRevision  ConfigRevision  `json:"config_revision"`
	Origin          *AcceptedOrigin `json:"origin,omitempty"`
	Upstream        *JobUpstream    `json:"upstream,omitempty"`
}

// JobCommand is explicit job content, never ordinary log/metric metadata.
// Environment values stay in the transient process spec, never in this record.
type JobCommand struct {
	Command         string   `json:"command"`
	Args            []string `json:"args"`
	Runtime         string   `json:"runtime"`
	Workdir         string   `json:"workdir"`
	ResolvedWorkdir string   `json:"resolved_workdir"`
	ResolvedRuntime string   `json:"resolved_runtime"`
	Executable      string   `json:"executable"`
	Argv            []string `json:"argv"`
}

// JobStartIntent is persisted before any OS launch.
type JobStartIntent struct {
	Producer JobProducer         `json:"producer"`
	Command  JobCommand          `json:"command"`
	Owner    HostProcessIdentity `json:"owner"`
	// LaunchTemp is the launch-scoped sandbox temp folder; Recover releases it
	// once the job's process group is confirmed dead.
	LaunchTemp string `json:"launch_temp,omitempty"`
}

type JobRecord struct {
	JobTarget
	JobStartIntent
	ReceiptID         OpaqueID             `json:"receipt_id"`
	State             JobState             `json:"state"`
	Outcome           JobOutcome           `json:"outcome,omitempty"`
	ControlRevision   int64                `json:"control_revision"`
	CancelRequested   bool                 `json:"cancel_requested"`
	ShutdownRequested bool                 `json:"shutdown_requested"`
	Process           *HostProcessIdentity `json:"process,omitempty"`
	Exit              *JobProcessExit      `json:"exit,omitempty"`
	// ExternalOutcomeUnconfirmed is separate from native root/group cleanup.
	ExternalOutcomeUnconfirmed bool                   `json:"external_outcome_unconfirmed,omitempty"`
	ResourceResolution         *JobResourceResolution `json:"resource_resolution,omitempty"`
	ReasonCode                 string                 `json:"reason_code,omitempty"`
	Cause                      string                 `json:"cause,omitempty"`
	// Output is the capture's coverage, recorded in the job file when the
	// capture opens, loses bytes or closes. Nil means no capture was opened.
	Output    *JobOutputCoverage `json:"output,omitempty"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
}

// JobControlActor is separate from the job's original producer. The ingress
// verifies this host-owned principal/endpoint before calling the job authority.
type JobControlActor struct {
	Endpoint    SurfaceEndpoint `json:"endpoint"`
	OperationID OpaqueID        `json:"operation_id,omitempty"`
	ToolCallID  OpaqueID        `json:"tool_call_id,omitempty"`
}

// JobCancelCommand is a stop. It carries no revision or expected id: JobID
// alone names the job, and JobAttemptID, when given, is resolved to the job's
// current attempt by the host. A repeat cancel succeeds (JobCancelAdmission.Disposition).
type JobCancelCommand struct {
	JobTarget
	CommandID OpaqueID        `json:"command_id"`
	Actor     JobControlActor `json:"-"`
	// Only the execution owner can tell when the journal is the sole replay check.
	LiveStopIndexFull bool `json:"-"`
}

// Admission fields are immutable. The separate action-state projection reports
// progress; an admission receipt never promises that termination was observed.
type JobActionReceipt struct {
	JobTarget
	// Empty Action on older records means cancel.
	Action            string           `json:"action,omitempty"`
	Waiter            *JobWaiterTarget `json:"waiter,omitempty"`
	CommandID         OpaqueID         `json:"command_id"`
	ReceiptID         OpaqueID         `json:"receipt_id"`
	ActionOperationID OpaqueID         `json:"action_operation_id"`
	TraceID           OpaqueID         `json:"trace_id"`
	Actor             JobControlActor  `json:"actor"`
	ExpectedRevision  int64            `json:"expected_revision"`
	AdmittedRevision  int64            `json:"admitted_revision"`
	CreatedAt         time.Time        `json:"created_at"`
	// Earlier damaged evidence could not establish whether this command key
	// was previously used. The current exact-target control was still saved.
	ReplayIdentityUncertainties []string `json:"replay_identity_uncertainties,omitempty"`
}

type JobActionState string

const (
	JobActionAdmitted  JobActionState = "admitted"
	JobActionRequested JobActionState = "termination_requested"
	JobActionStopped   JobActionState = "observed_stopped"
	JobActionCompleted JobActionState = "completed_before_cancel"
	JobActionFailed    JobActionState = "failed"
	// JobActionInterrupted: the job ended interrupted, so the cancel effect was not observed.
	JobActionInterrupted JobActionState = "interrupted"
	// JobActionUnavailable: no owned execution exists in this host to act on.
	JobActionUnavailable JobActionState = "unavailable"
)

type JobAction struct {
	Receipt    JobActionReceipt `json:"receipt"`
	State      JobActionState   `json:"state"`
	ReasonCode string           `json:"reason_code,omitempty"`
	UpdatedAt  time.Time        `json:"updated_at"`
	// ReplayIdentityObservation reports a later discovery without rewriting the
	// immutable receipt or claiming that the control effect failed.
	ReplayIdentityObservation string `json:"replay_identity_observation,omitempty"`
	// ProgressObservation qualifies the displayed state when earlier progress
	// could not be fully recovered from damaged durable evidence.
	ProgressObservation string `json:"progress_observation,omitempty"`
	// ReceiptNotSaved is set only when the store refused to write a control's receipt because the job's file would
	// be over the file bound with it (reason_code receipt_not_saved). It carries that size and the bound, so the
	// caller can act on them. A record that failed any other way, a refused read included, leaves it unset: the
	// receipt's status is then unknown (reason_code record_unavailable). State says what the control itself did.
	ReceiptNotSaved *JobFileOverBound `json:"receipt_not_saved,omitempty"`
}

// JobFileOverBound is the size a job's file would have been, and the file bound it is over.
type JobFileOverBound struct {
	FileBytes int64 `json:"file_bytes"`
	FileBound int64 `json:"file_bound"`
}

const (
	JobReplayPriorGlobalUnknown          = "prior_global_identity_unknown"
	JobReplayPriorTargetUnknown          = "prior_target_identity_unknown"
	JobReplayPriorTargetAndGlobalUnknown = "prior_target_and_global_identity_unknown"
	JobReplayPriorConflict               = "conflicting_prior_identity"
	JobProgressPriorUnknown              = "prior_progress_unknown"
)

// Limits bound durable metadata even when output is suppressed. Limits are
// implementation defaults pending their common ConfigAuthority live-edit join.
const (
	JobMaxActive        = 16
	JobMaxRecords       = 10000
	JobMaxActionsPerJob = 32
	JobMaxCommandBytes  = 64 << 10
)
