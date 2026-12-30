package seam

import (
	"context"
	"time"
)

const SchemaUsageSummary = "gormlin.usage.summary.v1"

type UsageFilter struct {
	AccountID       OpaqueID `json:"account_id,omitempty"`
	RouteInstanceID OpaqueID `json:"route_instance_id,omitempty"`
	ModelBindingID  OpaqueID `json:"model_binding_id,omitempty"`
	BillingLaneID   string   `json:"billing_lane_id,omitempty"`
	ConversationID  OpaqueID `json:"conversation_id,omitempty"`
}

// Nil window bounds select the current UTC calendar day, explicitly labeled.
// Cursor pins the resolved window/filter and last admission key. Each page is
// a fresh coherent capture.
// Calendar pagination sends the resolved date, not "today".
type UsageSummaryRequest struct {
	CalendarDate          string            `json:"calendar_date,omitempty"`
	CalendarTimezone      string            `json:"calendar_timezone,omitempty"`
	SelectedBindingID     OpaqueID          `json:"selected_binding_id,omitempty"`
	ContextConversationID OpaqueID          `json:"context_conversation_id,omitempty"`
	SelectedRouteModel    *RouteModelIntent `json:"selected_route_model,omitempty"`
	WindowStart           *time.Time        `json:"window_start,omitempty"`
	WindowEnd             *time.Time        `json:"window_end,omitempty"`
	Filter                UsageFilter       `json:"filter"`
	Limit                 int               `json:"limit,omitempty"`
	Cursor                string            `json:"cursor,omitempty"`
}

type UsageTotals struct {
	Counters           UsageCounters      `json:"counters"`
	TokenCoverage      UsageTokenCoverage `json:"token_coverage"`
	Attempts           int                `json:"attempts"`
	Calls              *int               `json:"calls"`
	UnmarkedCalls      int                `json:"unmarked_calls"`
	EffectAttempts     int                `json:"effect_attempts"`
	CompleteAttempts   int                `json:"complete_attempts"`
	PartialAttempts    int                `json:"partial_attempts"`
	UnobservedAttempts int                `json:"unobserved_attempts"`
}

// Token coverage describes the displayed input/output totals independently
// of request outcome, billing, pricing and optional ancillary counters.
type UsageTokenCoverage struct {
	InputGapAttempts  int `json:"input_gap_attempts"`
	OutputGapAttempts int `json:"output_gap_attempts"`
	PendingAttempts   int `json:"pending_attempts"`
}

type UsageBucket struct {
	VendorID                      string      `json:"vendor_id"`
	AccountID                     OpaqueID    `json:"account_id"`
	AccountLabel                  string      `json:"account_label"`
	RouteInstanceID               OpaqueID    `json:"route_instance_id"`
	RouteGeneration               int         `json:"route_generation"`
	RouteTypeID                   OpaqueID    `json:"route_type_id"`
	ModelBindingID                OpaqueID    `json:"model_binding_id"`
	VendorModelID                 string      `json:"vendor_model_id"`
	BillingLaneID                 string      `json:"billing_lane_id"`
	IntendedClass                 string      `json:"intended_class"`
	ObservedBillingClassification *string     `json:"observed_billing_classification"`
	BillingEvidenceClass          string      `json:"billing_evidence_class"`
	MoneyAmount                   *string     `json:"money_amount"`
	MoneyCurrency                 *string     `json:"money_currency"`
	Totals                        UsageTotals `json:"totals"`
}

type UsageAttemptView struct {
	Attribution         UsageAttribution              `json:"attribution"`
	EffectAt            *time.Time                    `json:"effect_at"`
	DispatchedAt        *time.Time                    `json:"dispatched_at"`
	FinishedAt          *time.Time                    `json:"finished_at"`
	NoEffectQualified   bool                          `json:"no_effect_qualified"`
	Outcome             string                        `json:"outcome"`
	Coverage            string                        `json:"coverage"`
	Reason              string                        `json:"reason"`
	StopReason          StopReason                    `json:"stop_reason,omitempty"`
	ObservedDestination ObservedDestination           `json:"observed_destination,omitempty"`
	Counters            UsageCounters                 `json:"counters"`
	EvidenceCount       int                           `json:"evidence_count"`
	FirstEvidenceID     OpaqueID                      `json:"first_evidence_id"`
	LatestEvidenceID    OpaqueID                      `json:"latest_evidence_id"`
	LastSource          string                        `json:"last_source"`
	LastObservedAt      *time.Time                    `json:"last_observed_at"`
	LastObservationID   OpaqueID                      `json:"last_observation_id,omitempty"`
	UsageEvidenceClass  string                        `json:"usage_evidence_class"`
	ReceiptID           OpaqueID                      `json:"receipt_id"`
	ProviderRequestID   string                        `json:"provider_request_id"`
	ProviderSession     *ProviderSession              `json:"provider_session"`
	NativeContinuation  *ContinuationDecision         `json:"native_continuation,omitempty"`
	LastObservation     *UsageObservation             `json:"last_observation"`
	PolicyDecision      *RequestPolicyDecision        `json:"policy_decision,omitempty"`
	TimePolicyDecision  *TimePolicyDecision           `json:"time_policy_decision,omitempty"`
	MoneyPolicyDecision *MoneyPolicyDecision          `json:"money_policy_decision,omitempty"`
	PolicyAuthorization *PolicyAdmissionAuthorization `json:"policy_authorization,omitempty"`
	// RecordedCost is the cost the usage line carried when the request
	// finished. Only a view rebuilt from a usage line has one; valuation
	// returns it instead of re-pricing the request at today's rates.
	RecordedCost *UsageRecordedCost `json:"recorded_cost,omitempty"`
	// HostEstimate is set when Counters are the host's estimate, not the
	// provider's count (Coverage is then "estimated").
	HostEstimate *UsageHostEstimate `json:"host_estimate,omitempty"`
}

// UsageRecordedCost is the estimated money a finished request was valued at.
type UsageRecordedCost struct {
	// Pricing evidence for the evaluator, not new fields on the query wire.
	MissingCategories []string  `json:"-"`
	ModelDisplayName  string    `json:"-"`
	Amount            string    `json:"amount"`
	Currency          string    `json:"currency"`
	Coverage          string    `json:"coverage"`
	At                time.Time `json:"at"`
	// ContextBand and ContextThresholdTokens are the input-size band the
	// request was priced in; empty for models with no band.
	ContextBand            string `json:"context_band,omitempty"`
	ContextThresholdTokens *int64 `json:"context_threshold_tokens,omitempty"`
}

type UsageSummaryReply struct {
	UnavailableAttempts   int                      `json:"unavailable_attempts,omitempty"`
	CalendarDate          string                   `json:"calendar_date"`
	CalendarTimezone      string                   `json:"calendar_timezone"`
	Providers             []UsageGroup             `json:"providers"`
	Agents                []UsageGroup             `json:"agents"`
	Sessions              []UsageGroup             `json:"sessions"`
	Lanes                 []UsageGroup             `json:"lanes"`
	Live                  UsageLiveProjection      `json:"live"`
	ContextWindow         ContextWindowMeasurement `json:"context_window"`
	Revision              string                   `json:"revision"`
	AsOf                  time.Time                `json:"as_of"`
	WindowStart           time.Time                `json:"window_start"`
	WindowEnd             time.Time                `json:"window_end"`
	Timezone              string                   `json:"timezone"`
	Filter                UsageFilter              `json:"filter"`
	Totals                UsageTotals              `json:"totals"`
	Buckets               []UsageBucket            `json:"buckets"`
	Attempts              []UsageAttemptView       `json:"attempts"`
	Valuation             *UsageValuationReply     `json:"valuation,omitempty"`
	ValuationReason       string                   `json:"valuation_reason,omitempty"`
	WindowValuation       *UsageWindowValuation    `json:"window_valuation,omitempty"`
	WindowValuationReason string                   `json:"window_valuation_reason,omitempty"`
	PlanCredits           []UsagePlanCredit        `json:"plan_credits"`
	Allowances            []AccountAllowance       `json:"allowances"`
	PlanCreditReason      string                   `json:"plan_credit_reason,omitempty"`
	Billing               *BillingSummary          `json:"billing,omitempty"`
	NextCursor            string                   `json:"next_cursor"`
	Error                 *TypedError              `json:"error,omitempty"`
}

type UsageContextReader interface {
	LatestConversationAttempt(context.Context, OpaqueID) (*UsageAttemptView, error)
}

// UsageRecentContextReader is an optional bounded read of the newest admitted
// conversation attempts (newest first, compaction requests excluded). It lets
// the context measurement estimate occupancy across a model switch.
type UsageRecentContextReader interface {
	RecentConversationAttempts(ctx context.Context, conversationID OpaqueID, limit int) ([]UsageAttemptView, error)
}

// UsagePriorContextReader is an optional durable read of the latest completed
// same-selection attempt before an admission. It does not change accounting's
// LatestConversationAttempt behavior or any other reader's contract.
type UsagePriorContextReader interface {
	PreviousCompletedContextAttempt(context.Context, UsageAttribution) (*UsageAttemptView, error)
}

// UsageModelWindowReader reads earlier window evidence from this exact accepted
// operation. It never substitutes another conversation or logical selection.
type UsageModelWindowReader interface {
	RetainedOperationModelWindow(context.Context, UsageAttribution) (*UsageAttemptView, error)
}

type UsageReader interface {
	Summary(context.Context, UsageSummaryRequest) (UsageSummaryReply, error)
}
