package pricing

import (
	"github.com/jeffpierce/gormlin/internal/seam"
)

func compatRequest(account, model string) seam.PricingEstimateRequest {
	n := func(v int64) *int64 { return &v }
	return seam.PricingEstimateRequest{AttemptID: seam.OpaqueID("attempt-" + account + model), AccountID: seam.OpaqueID(account),
		RouteInstanceID: "route-1", VendorID: seam.PricingVendorForCompatAccount(account), VendorModelID: model,
		Kind: seam.PricingEstimatedAPI, ServiceTier: "standard", UsageCoverage: "complete",
		Counters: seam.UsageCounters{InputTokens: n(2000000), OutputTokens: n(500000), CacheReadTokens: n(0), CacheWriteTokens: n(0)}}
}
