package seam

import "time"

// Allowance is a subscription's included-usage state as the provider reported
// it on one response: the 5-hour and weekly windows and the paid-overage pool.
// It is display evidence only; nothing in the host decides from it.
//
// A nil pointer means the provider said nothing about that part. It is never
// zero: an overage-claimed response carries no 5h/7d family at all, and a zero
// there would read as an all-clear for exactly the turns that cost money.
type Allowance struct {
	FiveHour *AllowanceWindow  `json:"five_hour,omitempty"`
	SevenDay *AllowanceWindow  `json:"seven_day,omitempty"`
	Overage  *AllowanceOverage `json:"overage,omitempty"`
	// RepresentativeClaim names the pool the provider billed this response
	// against: "five_hour" or "seven_day" is the included allowance, "overage"
	// is paid extra usage.
	RepresentativeClaim string `json:"representative_claim,omitempty"`
	// OverageBilled is true when the provider claimed this response against
	// paid extra usage (claim, in-use flag, or non-zero overage utilization).
	OverageBilled bool `json:"overage_billed,omitempty"`
	// SuspectedOverage is OverageBilled while both included windows were
	// measured and below 90 percent: paying for capacity already bought.
	SuspectedOverage bool `json:"suspected_overage,omitempty"`
}

// AllowanceWindow is one included-allowance window. Utilization is the
// fraction the provider reported, 0 to 1; ResetsAt is absent when the provider
// sent no usable reset time.
type AllowanceWindow struct {
	Utilization float64    `json:"utilization"`
	Status      string     `json:"status,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// AccountAllowance is one subscription account's newest reported allowance.
// Allowance is nil, and ObservedAt absent, when no response of the account has
// carried one.
type AccountAllowance struct {
	UnavailableAttemptID OpaqueID   `json:"unavailable_attempt_id,omitempty"`
	AccountID            OpaqueID   `json:"account_id"`
	AccountLabel         string     `json:"account_label"`
	VendorID             string     `json:"vendor_id"`
	ObservedAt           *time.Time `json:"observed_at,omitempty"`
	Allowance            *Allowance `json:"allowance,omitempty"`
}

// AllowanceOverage is the paid extra-usage pool.
type AllowanceOverage struct {
	Utilization float64 `json:"utilization"`
	Status      string  `json:"status,omitempty"`
	InUse       bool    `json:"in_use,omitempty"`
}
