package usage

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func rateAttempt(model, account, route, outcome string, input int64, at time.Time, elapsed time.Duration) attemptState {
	finished := at.Add(elapsed)
	a := seam.UsageAttribution{}
	a.SelectedBinding.VendorModelID, a.SelectedBinding.AccountID, a.SelectedBinding.RouteInstanceID = model, seam.OpaqueID(account), seam.OpaqueID(route)
	return attemptState{view: seam.UsageAttemptView{Attribution: a, Outcome: outcome, DispatchedAt: &at, FinishedAt: &finished,
		Counters: seam.UsageCounters{InputTokens: &input}}}
}

// RequestRate is the median seconds per input token over the newest 20
// completed requests of at least 1,000 input tokens on the same account,
// route and model; other requests are not measured.
func TestRequestRateMedianOfNewestQualifyingRequests(t *testing.T) {
	b := newBook()
	base := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	add := func(i int, st attemptState) { b.attempts[seam.OpaqueID(fmt.Sprint(i))] = st }
	// 5 old requests at 1 s / 1,000 tokens, then 21 new ones at 2 s, 3 s, 4 s ... (each 10,000 tokens).
	for i := 0; i < 5; i++ {
		add(i, rateAttempt("m", "acct", "route", "completed", 1000, base.Add(time.Duration(i)*time.Second), time.Second))
	}
	for i := 0; i < 21; i++ {
		add(100+i, rateAttempt("m", "acct", "route", "completed", 10000, base.Add(time.Hour+time.Duration(i)*time.Second), time.Duration(20+i)*time.Second))
	}
	// Not measured: too small, failed, another model, another route.
	add(200, rateAttempt("m", "acct", "route", "completed", 999, base.Add(2*time.Hour), time.Hour))
	add(201, rateAttempt("m", "acct", "route", "failed", 10000, base.Add(2*time.Hour), time.Hour))
	add(202, rateAttempt("other", "acct", "route", "completed", 10000, base.Add(2*time.Hour), time.Hour))
	add(203, rateAttempt("m", "acct", "route2", "completed", 10000, base.Add(2*time.Hour), time.Hour))
	query := rateAttempt("m", "acct", "route", "", 0, base, 0).view.Attribution
	rate, samples := b.requestRate(query)
	// The newest 20 of the 21 are 21 s ... 40 s per 10,000 tokens; their median is 30.5 s.
	if samples != 20 || math.Abs(rate-30.5/10000) > 1e-12 {
		t.Fatalf("rate %v over %d samples; want %v over 20", rate, samples, 30.5/10000)
	}
	if rate, samples := newBook().requestRate(query); rate != 0 || samples != 0 {
		t.Fatalf("empty ledger: %v, %d", rate, samples)
	}
}

// QuoteInputTokens asks the installed quoter about input tokens only, with
// no output and no cache, and reports a missing quoter by cause.
func TestQuoteInputTokensAsksForInputOnly(t *testing.T) {
	s := &Store{attempts: newBook()}
	if _, cause := s.QuoteInputTokens(context.Background(), seam.UsageAttribution{}, 5); cause != "pricing_quote_unavailable" {
		t.Fatalf("no quoter: cause %q", cause)
	}
	var seen seam.UsageCounters
	s.SetMoneyPriceQuoter(func(_ context.Context, view seam.UsageAttemptView) (seam.PricingEstimate, string) {
		seen = view.Counters
		return seam.PricingEstimate{}, ""
	})
	s.QuoteInputTokens(context.Background(), seam.UsageAttribution{}, 12345)
	if *seen.InputTokens != 12345 || *seen.OutputTokens != 0 || *seen.CacheReadTokens != 0 || *seen.CacheWriteTokens != 0 {
		t.Fatalf("counters asked: in %d out %d cache %d/%d", *seen.InputTokens, *seen.OutputTokens, *seen.CacheReadTokens, *seen.CacheWriteTokens)
	}
}
