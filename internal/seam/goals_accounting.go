package seam

import "time"

// GoalUsageMembership is the authoritative, explicit allocation of one
// canonical usage attempt. It never implies sharing with another goal.
type GoalUsageMembership struct {
	AttemptID    OpaqueID `json:"attempt_id"`
	GoalRevision uint64   `json:"goal_revision"`
	WorkRole     string   `json:"work_role"`
}

type GoalAccountingView struct {
	ObservedAt            time.Time                `json:"observed_at"`
	GoalRevision          uint64                   `json:"goal_revision"`
	ElapsedSeconds        *string                  `json:"elapsed_seconds,omitempty"`
	Counters              UsageCounters            `json:"counters"`
	Coverage              string                   `json:"coverage"`
	Reason                string                   `json:"reason,omitempty"`
	Attempts              []GoalAttemptAccounting  `json:"attempts"`
	RoleTotals            []GoalRoleAccounting     `json:"role_totals"`
	Breakdowns            []GoalIdentityAccounting `json:"breakdowns"`
	Spend                 []GoalSpendAccounting    `json:"spend"`
	UnallocatedAttemptIDs []OpaqueID               `json:"unallocated_attempt_ids"`
	Efficiency            GoalEfficiencyAccounting `json:"efficiency"`
}

type GoalAttemptAccounting struct {
	Membership         GoalUsageMembership     `json:"membership"`
	OperationID        OpaqueID                `json:"operation_id"`
	TraceID            OpaqueID                `json:"trace_id"`
	DispatchOrdinal    int                     `json:"dispatch_ordinal"`
	EffectAt           *time.Time              `json:"effect_at,omitempty"`
	DispatchedAt       *time.Time              `json:"dispatched_at,omitempty"`
	FinishedAt         *time.Time              `json:"finished_at,omitempty"`
	EvidenceCount      int                     `json:"evidence_count"`
	FirstEvidenceID    OpaqueID                `json:"first_evidence_id,omitempty"`
	LatestEvidenceID   OpaqueID                `json:"latest_evidence_id,omitempty"`
	LastObservationID  OpaqueID                `json:"last_observation_id,omitempty"`
	LastObservedAt     *time.Time              `json:"last_observed_at,omitempty"`
	UsageEvidenceClass string                  `json:"usage_evidence_class,omitempty"`
	Reason             string                  `json:"reason,omitempty"`
	VendorID           string                  `json:"vendor_id,omitempty"`
	AccountID          OpaqueID                `json:"account_id,omitempty"`
	RouteID            OpaqueID                `json:"route_id,omitempty"`
	RouteGeneration    int                     `json:"route_generation,omitempty"`
	ModelID            string                  `json:"model_id,omitempty"`
	BillingLaneID      string                  `json:"billing_lane_id,omitempty"`
	IntendedClass      string                  `json:"intended_class,omitempty"`
	Outcome            string                  `json:"outcome"`
	NoEffectQualified  bool                    `json:"no_effect_qualified"`
	Coverage           string                  `json:"coverage"`
	Counters           UsageCounters           `json:"counters"`
	Valuations         []UsageAttemptValuation `json:"valuations"`
}

type GoalRoleAccounting struct {
	WorkRole string        `json:"work_role"`
	Counters UsageCounters `json:"counters"`
	Coverage string        `json:"coverage"`
}

type GoalIdentityAccounting struct {
	WorkRole        string        `json:"work_role"`
	VendorID        string        `json:"vendor_id,omitempty"`
	AccountID       OpaqueID      `json:"account_id,omitempty"`
	RouteID         OpaqueID      `json:"route_id,omitempty"`
	RouteGeneration int           `json:"route_generation,omitempty"`
	ModelID         string        `json:"model_id,omitempty"`
	BillingLaneID   string        `json:"billing_lane_id,omitempty"`
	AttemptIDs      []OpaqueID    `json:"attempt_ids"`
	Counters        UsageCounters `json:"counters"`
	Coverage        string        `json:"coverage"`
}

type GoalSpendAccounting struct {
	Kind           string     `json:"kind"`
	VendorIDs      []string   `json:"vendor_ids,omitempty"`
	Currency       string     `json:"currency,omitempty"`
	ValuedSubtotal *string    `json:"valued_subtotal,omitempty"`
	Amount         *string    `json:"amount,omitempty"`
	Coverage       string     `json:"coverage"`
	Reason         string     `json:"reason,omitempty"`
	EstimateIDs    []OpaqueID `json:"estimate_ids"`
}

type GoalEfficiencyAccounting struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// GoalAccountingSnapshot is an append-only snapshot attached to one exact
// completion receipt. Repeated append with the same fingerprint is idempotent.
type GoalAccountingSnapshot struct {
	SnapshotID          OpaqueID           `json:"snapshot_id"`
	GoalID              OpaqueID           `json:"goal_id"`
	CompletionReceiptID OpaqueID           `json:"completion_receipt_id"`
	GoalRevision        uint64             `json:"goal_revision"`
	EvidenceFingerprint string             `json:"evidence_fingerprint"`
	State               string             `json:"state"`
	Reason              string             `json:"reason,omitempty"`
	CreatedAt           time.Time          `json:"created_at"`
	Accounting          GoalAccountingView `json:"accounting"`
	// Requests says why the accounting names no requests although the completion
	// had some; empty when it names them or there were none.
	Requests string `json:"requests,omitempty"`
}
