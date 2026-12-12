package pricing

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// PublishCompatRates records one account's stated rates as a snapshot keyed by
// the account's own pricing identity. An empty successful publication replaces
// current prices with an empty snapshot; old snapshots remain historical evidence.
// A rate for seam.CompatEveryModel prices every model of the account.
func (s *Store) PublishCompatRates(accountID, source string, rates []seam.CompatModelRate) {
	if accountID == "" {
		return
	}
	vendor := seam.PricingVendorForCompatAccount(accountID)
	sorted := append([]seam.CompatModelRate(nil), rates...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Model < sorted[j].Model })
	rows := make([]seam.PricingRate, 0, len(sorted)*2)
	var digest strings.Builder
	for _, r := range sorted {
		digest.WriteString(r.Model + "|" + r.InputPerMillion + "|" + r.OutputPerMillion + "\n")
		for _, cat := range []struct{ name, price string }{{"input", r.InputPerMillion}, {"output", r.OutputPerMillion}} {
			price := cat.price
			rows = append(rows, seam.PricingRate{VendorID: vendor, VendorModelID: r.Model, ModelDisplayName: r.Model,
				ServiceTier: "standard", Category: cat.name, Currency: "USD", PricePerMillion: &price, Available: true,
				SourceLocator: "account:" + accountID, RateSource: source})
		}
	}
	sum := sha256.Sum256([]byte(digest.String()))
	now := time.Now().UTC()
	snapshot := seam.PricingSnapshot{SnapshotID: seam.NewOpaqueID(), VendorID: vendor, SourceURL: "account:" + accountID + ":" + source,
		ContentSHA256: hex.EncodeToString(sum[:]), ObservedAt: now, ParserVersion: "compat_account_v1",
		CalculationVersion: seam.PricingCalculationV1, Currency: "USD", Rates: rows}
	status := seam.PricingStatus{ObservationID: seam.NewOpaqueID(), VendorID: vendor, SourceURL: snapshot.SourceURL, State: "available",
		LastObservedAt: &now, LastSuccessAt: &now, ContentSHA256: snapshot.ContentSHA256, ParserVersion: snapshot.ParserVersion,
		SnapshotID: snapshot.SnapshotID}
	s.mem.addSnapshot(snapshot, status)
	effect := "current_account_prices_replaced"
	if len(rows) == 0 {
		effect = "current_account_prices_withdrawn"
	}
	s.log.Info("pricing: account rates published", "module", "pricing", "vendor", vendor, "source", source,
		"models", len(sorted), "snapshot_id", snapshot.SnapshotID, "effect", effect)
}

// compatEveryModelRate says whether rate is an OpenAI-compatible account's
// typed price (Model seam.CompatEveryModel) for the account and tier the
// request names: that one rate prices every model of the account.
func compatEveryModelRate(rate *seam.PricingRate, request seam.PricingEstimateRequest) bool {
	return rate.VendorModelID == seam.CompatEveryModel && rate.VendorID == request.VendorID && request.VendorModelID != "" &&
		strings.HasPrefix(request.VendorID, seam.PricingSourceOpenAICompat+":") && rate.ServiceTier == request.ServiceTier
}

// compatModelRowExists says whether the snapshot holds the requested model's
// own typed row for category. That row prices the model; the account-wide row
// (seam.CompatEveryModel) then does not, so the two never count as ambiguous.
func compatModelRowExists(snapshot *seam.PricingSnapshot, request seam.PricingEstimateRequest, category string) bool {
	for i := range snapshot.Rates {
		rate := &snapshot.Rates[i]
		if rate.Category == category && rate.VendorID == request.VendorID && rate.VendorModelID == request.VendorModelID &&
			rate.ServiceTier == request.ServiceTier {
			return true
		}
	}
	return false
}

var _ seam.CompatRatePublisher = (*Store)(nil)
