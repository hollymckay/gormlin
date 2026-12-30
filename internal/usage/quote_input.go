package usage

import (
	"context"
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// rateMinInputTokens is the smallest request RequestRate measures: 1,000
// input tokens. A one-record embedding (a recall query, one saved memory) is
// dominated by its round trip, so its seconds per token would overstate a
// batch's by about the batch size.
const rateMinInputTokens = 1000

// rateSamples is how many recent requests RequestRate takes the median of.
const rateSamples = 20

// QuoteInputTokens prices one request on a's route and model that sends
// input tokens and receives none (an embedding request), by the quoter money
// admission uses, at the standard tier. It keeps nothing. cause is the
// quoter's typed cause when no price applies, and
// "pricing_quote_unavailable" before a quoter is installed.
func (s *Store) QuoteInputTokens(ctx context.Context, a seam.UsageAttribution, input int64) (seam.PricingEstimate, string) {
	if s.moneyQuoter == nil {
		return seam.PricingEstimate{}, "pricing_quote_unavailable"
	}
	return s.moneyQuoter(ctx, quoteView(a, s.attempts.lastDestination(a), input, 0))
}

// RequestRate is the median elapsed seconds per input token, from dispatch to
// finish, over the newest rateSamples completed requests on a's account,
// route and model with at least rateMinInputTokens input tokens, and how many
// requests it is the median of (0 when none qualify).
func (s *Store) RequestRate(a seam.UsageAttribution) (float64, int) {
	return s.attempts.requestRate(a)
}

func (b *book) requestRate(a seam.UsageAttribution) (float64, int) {
	model, account, route := requestModel(a), a.SelectedBinding.AccountID, a.SelectedBinding.RouteInstanceID
	b.mu.RLock()
	samples := append([]sample(nil), b.samples[rateKey{account, route, model}]...)
	for id := range b.attempts {
		v := b.attempts[id].view
		at := v.Attribution
		if v.Outcome != "completed" || v.DispatchedAt == nil || v.FinishedAt == nil || v.Counters.InputTokens == nil ||
			*v.Counters.InputTokens < rateMinInputTokens || requestModel(at) != model ||
			at.SelectedBinding.AccountID != account || at.SelectedBinding.RouteInstanceID != route {
			continue
		}
		elapsed := v.FinishedAt.Sub(*v.DispatchedAt).Seconds()
		if elapsed <= 0 {
			continue
		}
		samples = append(samples, sample{at: v.DispatchedAt.UnixNano(), rate: elapsed / float64(*v.Counters.InputTokens)})
	}
	b.mu.RUnlock()
	sort.Slice(samples, func(i, j int) bool { return samples[i].at > samples[j].at })
	if len(samples) > rateSamples {
		samples = samples[:rateSamples]
	}
	if len(samples) == 0 {
		return 0, 0
	}
	rates := make([]float64, len(samples))
	for i := range samples {
		rates[i] = samples[i].rate
	}
	sort.Float64s(rates)
	mid := len(rates) / 2
	if len(rates)%2 == 1 {
		return rates[mid], len(rates)
	}
	return (rates[mid-1] + rates[mid]) / 2, len(rates)
}
