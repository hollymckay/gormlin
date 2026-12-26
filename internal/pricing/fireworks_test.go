package pricing

import (
	"context"
	"os"

	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// testdata/fireworks_serverless_pricing.md is
// https://docs.fireworks.ai/serverless/pricing.md as fetched 2026-12-13.
func fireworksFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/fireworks_serverless_pricing.md")
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func fireworksStore(t *testing.T) *Store {
	t.Helper()
	page, err := parseSource(context.Background(), "fireworks", fireworksFixture(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := seam.PricingSnapshot{SnapshotID: "snap-fw", VendorID: "fireworks", SourceURL: fireworksSourceURL, Currency: "USD"}
	for _, item := range page.rates {
		snapshot.Rates = append(snapshot.Rates, item.rate)
	}
	store := NewStore(nil, nil, nil)
	store.mem.addSnapshot(snapshot, seam.PricingStatus{VendorID: "fireworks", State: "available"})
	return store
}

// The 2026-12-12 21:23 PST probe on the Spot model ID
// (accounts/fireworks/routers/deepseek-v4p1-flash-spot: 275 in, 146 cached,
// 23 out) was recorded as unpriced. Spot rates are $0.15 / $0.003 / $0.60:
// 129 × 0.15 + 146 × 0.003 + 23 × 0.60 = 33.588 per 1M = $0.000033588.
func TestFireworksSpotModelIDPricedAtSpotRates(t *testing.T) {
	store := fireworksStore(t)
	store.PublishCompatSource("acct-fw", "fireworks")
	n := func(v int64) *int64 { return &v }
	request := compatRequest("acct-fw", "accounts/fireworks/routers/deepseek-v4p1-flash-spot")
	request.Counters = seam.UsageCounters{InputTokens: n(275), CacheReadTokens: n(146), OutputTokens: n(23)}
	got, err := store.Estimate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if got.Coverage != "complete" || got.Amount == nil || *got.Amount != "0.000033588" {
		t.Fatalf("coverage %q amount %v missing %v, want complete 0.000033588", got.Coverage, got.Amount, got.MissingCategories)
	}
}
