package pricing

import (
	"context"
	"fmt"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Quote prices a request with exactly the rate selection and arithmetic an
// Estimate uses, against the named snapshot or the vendor's latest, and keeps
// nothing: no estimate is saved or logged. It prices requests that have not
// happened (Auto comparing what one message would cost on each candidate);
// a request that happened is always an Estimate.
func (s *Store) Quote(ctx context.Context, request seam.PricingEstimateRequest) (seam.PricingEstimate, error) {
	if err := validEstimateRequest(request); err != nil {
		return seam.PricingEstimate{}, err
	}
	request = s.resolveVendor(request)
	var snapshot *seam.PricingSnapshot
	if request.PricingSnapshotID != "" {
		named, err := s.Snapshot(ctx, request.PricingSnapshotID)
		if err != nil {
			return seam.PricingEstimate{}, err
		}
		if named.VendorID != request.VendorID {
			return seam.PricingEstimate{}, fmt.Errorf("pricing: selected snapshot vendor differs from quote")
		}
		snapshot = &named
	} else if latest, err := s.latestSnapshot(ctx, request.VendorID); err != nil {
		return seam.PricingEstimate{}, err
	} else {
		snapshot = latest
	}
	if snapshot != nil {
		completeAnthropicModelIdentity(&request, *snapshot)
	}
	return estimateResult(request, snapshot, ""), nil
}
