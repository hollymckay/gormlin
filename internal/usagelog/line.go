// Package usagelog is the usage home: usage/<YYYY-MM>.jsonl under the data
// root, append-only. Every
// total, ceiling, warning and graph is computed from these lines in memory.
// This package owns the files; usage, billing and subscriptioncomparison
// append through one Log so a single mutex serializes the writes.
package usagelog

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Line kinds.
const (
	KindObservation = "observation" // a late snapshot, never a second charge
	KindRequest     = "request"     // one provider request
	KindCharge      = "charge"      // a subscription charge the operator recorded
	KindBilling     = "billing"     // a provider billing report Gormlin fetched
)

// Line is one line of a month file. Request fields sit at the top level of a
// request line (flattened by the embedded pointer); a charge or billing line
// carries its own payload.
type Line struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"time"`
	*Request
	Charge  *seam.SubscriptionChargeEvidence `json:"charge,omitempty"`
	Late    *LateObservation                 `json:"late,omitempty"`
	Billing *seam.BillingReport              `json:"billing,omitempty"`
}

// LateObservation carries evidence separately so replay never revalues the request.
type LateObservation struct {
	Attempt     seam.OpaqueID         `json:"attempt"`
	Operation   seam.OpaqueID         `json:"operation"`
	Event       seam.OpaqueID         `json:"event"`
	Observation seam.UsageObservation `json:"observation"`
}

// Request is one provider request: who asked, through which account and
// route, for which model, what it consumed and what it cost.
type Request struct {
	Attempt      seam.OpaqueID  `json:"attempt"`
	Operation    seam.OpaqueID  `json:"operation"`
	Conversation seam.OpaqueID  `json:"conversation"`
	Agent        seam.OpaqueID  `json:"agent,omitempty"`
	AgentRun     *seam.OpaqueID `json:"agent_run,omitempty"`
	Purpose      string         `json:"purpose,omitempty"`
	RequestedBy  string         `json:"requested_by,omitempty"`
	// Generation is the conversation's committed generation the request was
	// made on and DispatchOrdinal its 1-based place among its operation's
	// requests: the context meter orders a conversation's requests by them, not
	// by the clock. A line without dispatch_ordinal predates them.
	Generation      int `json:"generation,omitempty"`
	DispatchOrdinal int `json:"dispatch_ordinal,omitempty"`

	Account         seam.OpaqueID      `json:"account"`
	AccountLabel    string             `json:"account_label,omitempty"`
	Vendor          string             `json:"vendor"`
	Route           seam.OpaqueID      `json:"route"`
	RouteGeneration int                `json:"route_generation,omitempty"`
	RouteType       seam.OpaqueID      `json:"route_type,omitempty"`
	Binding         seam.OpaqueID      `json:"binding,omitempty"`
	Model           string             `json:"model"`
	Mode            seam.ExecutionMode `json:"mode,omitempty"`
	// RouteModel is the exact route/model selection when the request was
	// admitted against one; policy scope and context fallbacks match on it.
	RouteModel *seam.RouteModelIntent `json:"route_model,omitempty"`
	// ModelWindow, ReplyMaxTokens, ContextWindowTokens, FullInputWindow and
	// ContextCompaction are what the request was admitted against; the
	// context meter reads them back for the request's own window and reserve.
	ModelWindow         *seam.UsageModelWindow          `json:"model_window,omitempty"`
	ReplyMaxTokens      int64                           `json:"reply_max_tokens,omitempty"`
	ContextWindowTokens *int64                          `json:"context_window_tokens,omitempty"`
	FullInputWindow     bool                            `json:"full_input_window,omitempty"`
	ContextCompaction   *seam.ContextCompactionSettings `json:"context_compaction,omitempty"`
	Lane                string                          `json:"lane"`
	Class               string                          `json:"class"`

	Outcome  string `json:"outcome"`
	Coverage string `json:"coverage"`
	Reason   string `json:"reason,omitempty"`
	// StopReason is why the provider ended the turn, when it said.
	StopReason seam.StopReason `json:"stop_reason,omitempty"`
	// Destination is where the serving endpoint reported the model runs,
	// read before sending; valuation prices a local run at no cost.
	Destination seam.ObservedDestination `json:"destination,omitempty"`

	Admitted   time.Time  `json:"admitted"`
	Effect     *time.Time `json:"effect,omitempty"`
	Dispatched *time.Time `json:"dispatched,omitempty"`
	Finished   *time.Time `json:"finished,omitempty"`

	seam.UsageCounters

	Cost *Cost `json:"cost,omitempty"`
	// HostEstimate is present when the counters above are the host's estimate
	// for a request the provider never counted.
	HostEstimate *seam.UsageHostEstimate `json:"host_estimate,omitempty"`

	CredentialRef        seam.CredentialReferenceID `json:"credential_ref,omitempty"`
	CredentialGeneration int64                      `json:"credential_generation,omitempty"`
	CredentialSource     string                     `json:"credential_source,omitempty"`
	NativeMode           string                     `json:"native_mode,omitempty"`
	SessionID            string                     `json:"session_id,omitempty"`
	TurnID               string                     `json:"turn_id,omitempty"`
	// ThreadBaseline and ThreadTotal are a native thread's lifetime counters
	// before this request and at its end; the next turn of the same thread
	// subtracts ThreadTotal.
	ThreadBaseline *seam.UsageCounters `json:"thread_baseline,omitempty"`
	ThreadTotal    *seam.UsageCounters `json:"thread_total,omitempty"`
	// Observation is the provider's last usage report for the request.
	Observation *seam.UsageObservation `json:"observation,omitempty"`
}

// Cost is the estimated money for a request when pricing could value it.
type Cost struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Coverage string `json:"coverage"`
	// ContextBand and ContextThresholdTokens say which input-size price band
	// the request paid. Omitted for models with no band. ContextBandBasis
	// says what decided it ("request_input_tokens", or for a native turn
	// summed over several requests "last_request_input_tokens", ...) and
	// ContextBandRequestInputTokens the single request's input it was decided
	// from (seam.PricingEstimate).
	ContextBand                   string `json:"context_band,omitempty"`
	ContextThresholdTokens        *int64 `json:"context_threshold_tokens,omitempty"`
	ContextBandBasis              string `json:"context_band_basis,omitempty"`
	ContextBandRequestInputTokens *int64 `json:"context_band_request_input_tokens,omitempty"`
}
