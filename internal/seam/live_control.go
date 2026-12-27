package seam

import (
	"context"
	"time"
)

// LiveControlAction is the small operator vocabulary. The provider adapter
// owns delivery; this seam owns process-local intent, fencing and effect
// observations. Commands and history end with the process; no restart or replay
// guarantee is provided.
type LiveControlAction string

const (
	LiveControlStop         LiveControlAction = "stop"
	LiveControlSteer        LiveControlAction = "steer"
	LiveControlDetach       LiveControlAction = "detach"
	LiveControlActionStop                     = LiveControlStop
	LiveControlActionSteer                    = LiveControlSteer
	LiveControlActionDetach                   = LiveControlDetach
)

const (
	LiveControlIntentRecorded = "intent_recorded"
	LiveControlEffectReserved = "effect_reserved"
	LiveControlIssued         = "issued"
	LiveControlAcknowledged   = "acknowledged"
	LiveControlTerminal       = "terminal"
	LiveControlDetached       = "detached"
	LiveControlRefused        = "refused_no_effect"
	LiveControlInterrupted    = "interrupted"
	LiveControlRejected       = "rejected"
	// LiveControlAlreadyDone is a repeat that succeeded: the operation was
	// already stopping, already in the background or already over. Nothing is
	// wrong; Disposition on the result says which.
	LiveControlAlreadyDone = "already_done"
)

// What a Stop or Detach found when it acted. A repeat is a success, never a
// refusal.
const (
	LiveDispositionActed             = "acted"
	LiveDispositionAlreadyStopping   = "already_stopping"
	LiveDispositionAlreadyBackground = "already_background"
	LiveDispositionAlreadyEnded      = "already_ended"
	LiveDispositionNotFound          = "not_found"
	// NotApplied: the host refused before attempting any write, so the effect is known to be none.
	LiveDispositionNotApplied = "not_applied"
	// What a steer did: it moved the commands the agent waited on to the
	// background and is read in the same turn; it cut the running turn and opens
	// the next one, also when a goal keeps the text from the running turn; or it
	// is read at the boundary the agent already sits at.
	LiveDispositionMoved     = "moved"
	LiveDispositionCut       = "cut"
	LiveDispositionDelivered = "delivered"
)

// LiveControlActor is host-stamped. Endpoint is a current authorization
// witness; OriginalActor on the command preserves the actor that admitted it.
// AI callers use the accepted operation/tool/origin coordinates and never send
// an actor identity selected by the model.
type LiveControlActor struct {
	PrincipalID     OpaqueID           `json:"principal_id"`
	Endpoint        *SurfaceEndpoint   `json:"endpoint,omitempty"`
	OperationID     OpaqueID           `json:"operation_id"`
	ToolCallID      string             `json:"tool_call_id,omitempty"`
	StandingAgentID OpaqueID           `json:"standing_agent_id"`
	ConfigRevision  ConfigRevision     `json:"config_revision"`
	Origin          AcceptedOrigin     `json:"origin"`
	DAG             *DAGWorkerIdentity `json:"-"`
}

// Name says who sent the control: the standing agent whose tool call sent it,
// the operator for a surface request with no calling operation, and nobody
// otherwise.
func (a LiveControlActor) Name() string {
	switch {
	case a.StandingAgentID != "":
		return string(a.StandingAgentID)
	case a.Endpoint != nil && a.OperationID == "":
		return CancelActorOperator
	}
	return CancelActorUnattributed
}

// LiveControlTarget is the immutable accepted target plus the provider's
// current registration snapshot. Credentials are references/generations only;
// auth material never enters this value.
type LiveControlTarget struct {
	PrincipalID           OpaqueID               `json:"principal_id"`
	OperationID           OpaqueID               `json:"operation_id"`
	TraceID               OpaqueID               `json:"trace_id"`
	AcceptedCommandID     OpaqueID               `json:"accepted_command_id"`
	AcceptedReceiptID     OpaqueID               `json:"accepted_receipt_id"`
	ConfigRevision        ConfigRevision         `json:"config_revision"`
	Conversation          ConversationCoordinate `json:"conversation"`
	MessageID             OpaqueID               `json:"message_id"`
	MessageGeneration     int                    `json:"message_generation"`
	Origin                AcceptedOrigin         `json:"origin"`
	Binding               BindingCoordinate      `json:"binding"`
	CredentialReferenceID CredentialReferenceID  `json:"credential_reference_id"`
	CredentialGeneration  int64                  `json:"credential_generation"`
	CredentialSource      string                 `json:"credential_source"`
	AuthClass             AuthClass              `json:"auth_class"`
	NativeHome            NativeHomeAffinity     `json:"native_home,omitzero"`
	UsageAttemptID        OpaqueID               `json:"usage_attempt_id"`
	UsageInvocationID     OpaqueID               `json:"usage_invocation_id"`
	BootEpoch             OpaqueID               `json:"boot_epoch"`
	RegistrationID        OpaqueID               `json:"registration_id"`
	ControlGeneration     uint64                 `json:"control_generation"`
	Provider              ProviderLiveState      `json:"provider"`
	Host                  *LiveHostState         `json:"host,omitempty"`
	ForegroundWaiters     []JobWaiterTarget      `json:"foreground_waiters,omitempty"`
	DAG                   *DAGWorkerTarget       `json:"dag,omitempty"`
}

// LiveControlBegin is one control request. Target.OperationID names the
// operation; every other Target field is resolved by the host when it acts.
// Stop needs nothing more. Detach names the waiting command by JobID or
// WaiterID. Steer carries Text.
type LiveControlBegin struct {
	CommandID OpaqueID          `json:"command_id"`
	Actor     LiveControlActor  `json:"actor"`
	Target    LiveControlTarget `json:"target"`
	Action    LiveControlAction `json:"action"`
	Text      string            `json:"text,omitempty"`
	JobID     OpaqueID          `json:"job_id,omitempty"`
	WaiterID  OpaqueID          `json:"waiter_id,omitempty"`
}

// SteerItem is a steer as the inbox item it is delivered as, whether the running
// turn takes it now or it waits in the queue: the operator's from a surface, else
// the calling agent's.
func (b LiveControlBegin) SteerItem() InboxItem {
	item := InboxItem{ItemID: b.CommandID, Origin: InboxOriginAgent, SourceRef: string(b.Actor.StandingAgentID), Content: TextContent(b.Text)}
	if b.Actor.Endpoint != nil {
		item.Origin, item.SourceRef = InboxOriginOperator, ""
	}
	return item
}

type LiveControlCommand struct {
	OperationID   OpaqueID           `json:"operation_id"`
	TraceID       OpaqueID           `json:"trace_id"`
	CommandID     OpaqueID           `json:"command_id"`
	ReceiptID     OpaqueID           `json:"receipt_id"`
	Digest        string             `json:"digest"`
	Action        LiveControlAction  `json:"action"`
	Text          string             `json:"text,omitempty"`
	Waiter        *JobWaiterTarget   `json:"waiter,omitempty"`
	Actor         LiveControlActor   `json:"actor"`
	OriginalActor LiveControlActor   `json:"original_actor"`
	Target        LiveControlTarget  `json:"target"`
	State         string             `json:"state"`
	CreatedAt     time.Time          `json:"created_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
	Result        *LiveControlResult `json:"result,omitempty"`
}

type LiveControlResult struct {
	State                      string               `json:"state"`
	Disposition                string               `json:"disposition,omitempty"`
	MovedJobIDs                []OpaqueID           `json:"moved_job_ids,omitempty"`
	SteerDelivery              *QueuedSteerDelivery `json:"steer_delivery,omitempty"`
	Detach                     *JobDetachAdmission  `json:"detach,omitempty"`
	RequestHandedOff           bool                 `json:"request_handed_off"`
	LocalCancellationRequested bool                 `json:"local_cancellation_requested"`
	Issued                     bool                 `json:"issued"`
	Acknowledged               bool                 `json:"acknowledged"`
	TerminalObserved           bool                 `json:"terminal_observed"`
	TerminalStatus             string               `json:"terminal_status,omitempty"`
	Reason                     string               `json:"reason,omitempty"`
	Failure                    *LiveControlFailure  `json:"failure,omitempty"`
	PriorFailure               *LiveControlFailure  `json:"prior_failure,omitempty"`
	ReturnedTurnID             string               `json:"returned_turn_id,omitempty"`
	ObservedProvider           ProviderLiveState    `json:"observed_provider"`
	FinishedAt                 time.Time            `json:"finished_at,omitzero"`
	Target                     LiveControlTarget    `json:"target"`
	NoEffect                   bool                 `json:"no_effect"`
	WithdrawnHold              *WithdrawnHold       `json:"withdrawn_hold,omitempty"`
}

// LiveControlFailure retains a bounded diagnostic without provider payloads.
type LiveControlFailure struct {
	Source  string `json:"source"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// LiveControlHistoryQuery reads retained commands after the live owner is gone.
type LiveControlHistoryQuery struct {
	OperationID    OpaqueID `json:"operation_id"`
	UsageAttemptID OpaqueID `json:"usage_attempt_id,omitempty"`
	Limit          int      `json:"limit"`
}

type LiveControlReceipt struct {
	OperationID OpaqueID          `json:"operation_id"`
	TraceID     OpaqueID          `json:"trace_id"`
	ReceiptID   OpaqueID          `json:"receipt_id"`
	CommandID   OpaqueID          `json:"command_id"`
	Action      LiveControlAction `json:"action"`
	State       string            `json:"state"`
	Digest      string            `json:"digest"`
	Text        string            `json:"text,omitempty"`
	Waiter      *JobWaiterTarget  `json:"waiter,omitempty"`
	Target      LiveControlTarget `json:"target"`
	Result      LiveControlResult `json:"result"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	FinishedAt  time.Time         `json:"finished_at,omitzero"`
}

// LiveControlStore is the process-local MessageAuthority control port. Its
// history does not survive process exit. Job, transcript and usage persistence
// belongs to their separate stores under the four-homes storage ruling.
// Keep locks short and never hold one over provider delivery.
//
// A control acts first and is recorded after: Record keeps the finished
// command for audit and never gates the effect. AuthorizeControl is the one
// check on who may control, and reports whether the accepted operation is on
// record so a no-op can say "already over" or "not found".
type LiveControlStore interface {
	Qualify(context.Context, LiveControlActor, LiveControlTarget) (LiveControlTarget, error)
	AuthorizeControl(context.Context, LiveControlActor, OpaqueID) (known bool, err error)
	Record(context.Context, LiveControlCommand) error
	Load(context.Context, LiveControlActor, OpaqueID) (LiveControlCommand, error)
	Finish(context.Context, LiveControlActor, OpaqueID, LiveControlResult) error
	History(context.Context, LiveControlActor, LiveControlHistoryQuery) ([]LiveControlReceipt, error)
}
