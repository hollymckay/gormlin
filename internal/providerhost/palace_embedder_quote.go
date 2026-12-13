package providerhost

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// QuoteRemote implements seam.PalaceRemoteEmbedder. It builds the attribution
// EmbedRemote would send under (same route, credential reference, billing lane
// and model) and asks the usage store's price quoter and measured request
// rate about it. Nothing is sent and nothing is written to the ledger: the
// credential lease is taken only because the attribution names its reference
// and generation.
func (e *PalaceEmbedder) QuoteRemote(ctx context.Context, request seam.PalaceRemoteQuoteRequest) (seam.PalaceRemoteQuote, error) {
	if request.Model == "" || request.InputTokens < 0 {
		return seam.PalaceRemoteQuote{}, palaceEmbedError("invalid_request", "An embedding quote needs a model and a token count of 0 or more.")
	}
	snapshot, err := e.admin.config.Read(ctx)
	if err != nil || snapshot.Config.Providers == nil {
		return seam.PalaceRemoteQuote{}, palaceEmbedError("config_unavailable", "Provider configuration is unavailable.")
	}
	route, _, cred, release, err := e.compatLease(ctx, snapshot, request.AccountID)
	if err != nil {
		return seam.PalaceRemoteQuote{}, err
	}
	defer release()
	usage, err := e.admin.routeUsage(ctx, snapshot, route, seam.ProviderAccountUpdate{CommandID: seam.NewOpaqueID(), AccountID: request.AccountID, Model: request.Model},
		cred, "palace_embedding")
	if err != nil {
		return seam.PalaceRemoteQuote{}, palaceEmbedError("embedding_usage_unqualified", "The embedding request could not be attributed in the usage ledger.")
	}
	attr := usage.Attribution
	attr.AttemptID, attr.DispatchOrdinal, attr.AdmittedAt = seam.NewOpaqueID(), 1, time.Now().UTC()
	estimate, cause := e.admin.resources.Usage.QuoteInputTokens(ctx, attr, request.InputTokens)
	rate, samples := e.admin.resources.Usage.RequestRate(attr)
	out := seam.PalaceRemoteQuote{Cause: cause, SecondsPerToken: rate, RateSamples: samples}
	if cause == "" && estimate.Amount != nil {
		out.Amount, out.Currency = estimate.Amount, estimate.Currency
	} else if out.Cause == "" {
		out.Cause = "pricing_amount_unavailable"
	}
	return out, nil
}
