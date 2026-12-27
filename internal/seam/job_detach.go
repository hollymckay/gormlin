package seam

import (
	"context"
	"time"
)

// JobParent is derived from the exact accepted dispatch, source usage attempt,
// and its immutable configuration revision. It is host evidence, never tool JSON.
type JobParent struct {
	OperationID        OpaqueID               `json:"operation_id"`
	CommandID          OpaqueID               `json:"command_id"`
	ReceiptID          OpaqueID               `json:"receipt_id"`
	UsageAttemptID     OpaqueID               `json:"usage_attempt_id"`
	Conversation       ConversationCoordinate `json:"conversation"`
	Binding            WorkBindingIntent      `json:"binding"`
	RouteModel         *RouteModelCoordinate  `json:"route_model,omitempty"`
	ConfigRevision     ConfigRevision         `json:"config_revision"`
	ParentWorkOriginID *OpaqueID              `json:"parent_work_origin_id,omitempty"`
}

// Qualification re-reads accepted GUI or work/DAG provenance. It may restore
// the durable endpoint into Actor, but must not invent a GUI attachment.
type JobSourceAuthority interface {
	QualifyJobProducer(context.Context, JobProducer) (JobProducer, JobParent, error)
	QualifyJobActor(context.Context, JobControlActor) (JobControlActor, error)
}

type JobWaiterIdentity struct {
	JobTarget
	WaiterID OpaqueID `json:"waiter_id"`
}
type JobWaiterTarget struct {
	JobWaiterIdentity
	Revision int64 `json:"revision"`
}
type JobWaiterState string

const (
	JobWaiterAttached    JobWaiterState = "attached"
	JobWaiterTransferred JobWaiterState = "transferred"
	JobWaiterTerminal    JobWaiterState = "terminal"
)

type JobForegroundIntent struct {
	Parent            JobParent     `json:"parent"`
	ExecutionDeadline time.Time     `json:"execution_deadline"`
	ExecutionTimeout  time.Duration `json:"execution_timeout_ns,omitempty"`
	ParentDeadline    time.Time     `json:"parent_deadline,omitzero"`
}
type JobWaiter struct {
	JobWaiterTarget
	JobForegroundIntent
	State             JobWaiterState `json:"state"`
	CreatedAt         time.Time      `json:"created_at"`
	TransferredAt     time.Time      `json:"transferred_at,omitzero"`
	TerminalAt        time.Time      `json:"terminal_at,omitzero"`
	TransferCommandID OpaqueID       `json:"transfer_command_id,omitempty"`
	TransferReceiptID OpaqueID       `json:"transfer_receipt_id,omitempty"`
	FenceReason       string         `json:"fence_reason,omitempty"`
	FencedAt          time.Time      `json:"fenced_at,omitzero"`
}
type JobForegroundAdmission struct {
	JobAdmission
	Waiter JobWaiter `json:"waiter"`
}
type JobForegroundResult struct {
	Status JobStatus `json:"status"`
	Waiter JobWaiter `json:"waiter"`
}
type JobDetachCommand struct {
	CommandID OpaqueID        `json:"command_id"`
	Target    JobWaiterTarget `json:"target"`
	Actor     JobControlActor `json:"-"`
}
type JobDetachAdmission struct {
	Job    JobRecord `json:"job"`
	Waiter JobWaiter `json:"waiter"`
	Action JobAction `json:"action"`
	// Refusal names what had already decided the job when the move arrived:
	// its execution deadline fired, it was cancelled or its turn stopped, the
	// host is shutting down, or another move already put it in the background.
	// Nothing was recorded for the move; the job keeps that outcome.
	Refusal JobDetachRefusal `json:"refusal,omitempty"`
}

// JobDetachRefusal is why a move to the background found the job already
// decided. Empty means the Jobs writer decided the move itself (Action).
type JobDetachRefusal string

const (
	JobDetachRefusedDeadline JobDetachRefusal = "execution_deadline_reached"
	JobDetachRefusedCancel   JobDetachRefusal = "cancel_requested"
	JobDetachRefusedShutdown JobDetachRefusal = "host_shutdown"
	JobDetachRefusedMoved    JobDetachRefusal = "already_moved"
	// Refused by the host before any write, so nothing was recorded and nothing
	// moved: a parent-cancel or deadline fence owns the execution (Fenced), or the
	// waiter is attached but no live execution of it exists to move (NotLive).
	JobDetachRefusedFenced  JobDetachRefusal = "foreground_fenced"
	JobDetachRefusedNotLive JobDetachRefusal = "execution_not_live"
)

// StartForeground retains job+waiter+deadline before launch. parentLifetime is
// execution cancellation authority while attached; ctx only bounds admission.
// WaitForeground's ctx is observational. Detach releases that wait only after
// durable transfer, and that same transfer ends the execution deadline: from
// then on the job runs like a background job until it ends or is cancelled.
type ForegroundCommandJobs interface {
	StartForeground(ctx, parentLifetime context.Context, intent JobStartIntent, process JobProcessSpec, foreground JobForegroundIntent) (JobForegroundAdmission, error)
	WaitForeground(context.Context, JobControlActor, JobWaiterIdentity) (JobForegroundResult, error)
	ListForeground(context.Context, JobControlActor, OpaqueID) ([]JobWaiter, error)
	Detach(context.Context, JobDetachCommand) (JobDetachAdmission, error)
}

const (
	JobFenceParentCancelled                       = "parent_cancelled"
	JobFenceExecutionDeadline                     = "execution_deadline"
	JobActionDetached              JobActionState = "detached"
	JobActionCompletedBeforeDetach JobActionState = "completed_before_detach"
)

// A host callback uses immutable waiter identity, not a stale revision, to
// arbitrate parent cancellation or the saved deadline. Both are no-ops after
// transfer: the waiter's ExecutionDeadline is then the limit it had while
// attached, not one that still applies.
type JobForegroundFence struct {
	Job     JobRecord  `json:"job"`
	Waiter  JobWaiter  `json:"waiter"`
	Action  *JobAction `json:"action,omitempty"`
	Applied bool       `json:"applied"`
	// Refusal names what had already decided the waiter when a fence was not
	// applied; the fence recorded nothing and that outcome stands.
	Refusal JobFenceRefusal `json:"refusal,omitempty"`
}

// JobFenceRefusal names the decision a fence found already recorded.
type JobFenceRefusal string

const (
	JobFenceRefusedMoved    JobFenceRefusal = "moved_to_background_first"
	JobFenceRefusedDeadline JobFenceRefusal = "execution_deadline_first"
	JobFenceRefusedParent   JobFenceRefusal = "parent_cancelled_first"
	JobFenceRefusedCancel   JobFenceRefusal = "cancelled_first"
	JobFenceRefusedShutdown JobFenceRefusal = "shutdown_first"
	JobFenceRefusedEnded    JobFenceRefusal = "ended_first"
)

// These are additive ports; background JobRepository/CommandJobs remain valid.
// Existing concrete Settle must atomically settle any waiter and create exactly
// one result outbox row if it had transferred. No callback opens a nested writer.
type ForegroundJobRepository interface {
	AdmitForeground(context.Context, JobStartIntent, JobForegroundIntent) (JobForegroundAdmission, error)
	// AdmitBackground admits with the waiter already transferred to the parent,
	// so the job's result is delivered to it when the job ends.
	AdmitBackground(context.Context, JobStartIntent, JobParent) (JobForegroundAdmission, error)
	ReadWaiter(context.Context, JobWaiterIdentity) (JobWaiter, error)
	ListWaiters(ctx context.Context, principal, operation OpaqueID) ([]JobWaiter, error)
	TransferWaiter(context.Context, JobDetachCommand, HostProcessIdentity) (JobDetachAdmission, error)
	FenceForeground(context.Context, JobWaiterIdentity, HostProcessIdentity, string) (JobForegroundFence, error)
}
