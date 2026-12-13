package seam

// Wire requests for the pricing routes. The reply payloads are the pricing
// types in pricing.go and pricing_metadata.go.

const (
	SchemaPricingRefresh     = "gormlin.pricing.refresh.v1"
	SchemaPricingRecalculate = "gormlin.pricing.recalculate.v1"
)

// PricingVendor is a vendor whose published pricing Gormlin tracks.
type PricingVendor string

const (
	PricingVendorOpenAI    PricingVendor = "openai"
	PricingVendorAnthropic PricingVendor = "anthropic"
	PricingVendorGemini    PricingVendor = "gemini"
	PricingVendorOllama    PricingVendor = "ollama"
	PricingVendorFireworks PricingVendor = "fireworks"
)

// PricingReadAction selects what a gormlin.pricing.read.v1 query inspects.
type PricingReadAction string

const (
	PricingReadSnapshots PricingReadAction = "snapshots"
	PricingReadSnapshot  PricingReadAction = "snapshot"
	PricingReadEstimate  PricingReadAction = "estimate"
)

// PricingReadRequest is the gormlin.pricing.read.v1 query.
type PricingReadRequest struct {
	Action     PricingReadAction `json:"action"`
	VendorID   PricingVendor     `json:"vendor_id,omitempty"`
	SnapshotID OpaqueID          `json:"snapshot_id,omitempty"`
	EstimateID OpaqueID          `json:"estimate_id,omitempty"`
	Limit      int               `json:"limit,omitempty"`
	Cursor     string            `json:"cursor,omitempty"`
}

// PricingRefreshRequest is the gormlin.pricing.refresh.v1 command.
type PricingRefreshRequest struct {
	VendorID PricingVendor `json:"vendor_id"`
}

// PricingRecalculateRequest is the gormlin.pricing.recalculate.v1 command.
type PricingRecalculateRequest struct {
	EstimateID OpaqueID `json:"estimate_id"`
	SnapshotID OpaqueID `json:"snapshot_id"`
}

// ValidPricingVendor reports whether v is a tracked vendor.
func ValidPricingVendor(v PricingVendor) bool {
	switch v {
	case PricingVendorOpenAI, PricingVendorAnthropic, PricingVendorGemini, PricingVendorOllama, PricingVendorFireworks:
		return true
	}
	return false
}
