package seam

import "context"

type GoalControlEventKind string

const (
	GoalControlCreated               GoalControlEventKind = "goal_created"
	GoalControlResumed               GoalControlEventKind = "goal_resumed"
	GoalControlRevised               GoalControlEventKind = "goal_revised"
	GoalControlProgressed            GoalControlEventKind = "goal_progressed"
	GoalControlAutomaticContinuation GoalControlEventKind = "automatic_continuation"
)

// GoalControlCommandReceipt is a validated projection of the canonical saved
// command receipt. It is provenance, never a second command authority.
type GoalControlCommandReceipt struct {
	ReceiptID            OpaqueID   `json:"receipt_id"`
	CommandID            OpaqueID   `json:"command_id"`
	GoalID               OpaqueID   `json:"goal_id"`
	Revision             uint64     `json:"revision"`
	Action               GoalAction `json:"action"`
	Actor                GoalActor  `json:"actor"`
	SourceHumanMessageID OpaqueID   `json:"source_human_message_id,omitempty"`
}

// GoalControlDelivery records the inbox disposition that associated a saved
// decision with an operation. It is historical delivery provenance, never an
// admission or lifecycle authority.
type GoalControlDelivery struct {
	State string `json:"state"` // delivered or delivery_unconfirmed
	Cause string `json:"cause,omitempty"`
}

// GoalControlEvent joins a saved goal decision to the exact inbox batch that
// admitted one operation.
type GoalControlEvent struct {
	Kind                GoalControlEventKind       `json:"kind"`
	GoalID              OpaqueID                   `json:"goal_id"`
	GoalRevision        uint64                     `json:"goal_revision"`
	DecisionID          OpaqueID                   `json:"decision_id"`
	InboxItemIDs        []OpaqueID                 `json:"inbox_item_ids"`
	BoundaryCommandID   OpaqueID                   `json:"boundary_command_id,omitempty"`
	BoundaryOperationID OpaqueID                   `json:"boundary_operation_id,omitempty"`
	CommandReceipt      *GoalControlCommandReceipt `json:"command_receipt,omitempty"`
	Admission           *GoalContinuationAdmission `json:"admission,omitempty"`
	Delivery            *GoalControlDelivery       `json:"delivery,omitempty"`
}

// GoalControlEventAuthority reads host-authenticated control provenance from
// the existing continuation-decision records.
type GoalControlEventAuthority interface {
	GoalControlEventsForInboxItems(context.Context, OpaqueID, []OpaqueID) ([]GoalControlEvent, error)
	GoalControlEventsForOperation(context.Context, OpaqueID, OpaqueID) ([]GoalControlEvent, error)
	GoalControlEventsForOperations(context.Context, OpaqueID, []OpaqueID) (map[OpaqueID][]GoalControlEvent, error)
}
