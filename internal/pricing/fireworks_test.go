package pricing

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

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

func fireworksRate(t *testing.T, rates []parsedRate, model, display, tier, category string) seam.PricingRate {
	t.Helper()
	var found []seam.PricingRate
	for _, r := range rates {
		if r.rate.VendorModelID == model && (display == "" || r.rate.ModelDisplayName == display) && r.rate.ServiceTier == tier && r.rate.Category == category {
			found = append(found, r.rate)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s %q %s %s: %d rows", model, display, tier, category, len(found))
	}
	return found[0]
}

func price(t *testing.T, r seam.PricingRate) string {
	t.Helper()
	if !r.Available || r.PricePerMillion == nil {
		t.Fatalf("rate %s %s %s not available", r.VendorModelID, r.ServiceTier, r.Category)
	}
	return *r.PricePerMillion
}

func TestFireworksMarkdownRates(t *testing.T) {
	page, err := parseSource(context.Background(), "fireworks", fireworksFixture(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := func(slug string) string { return fireworksModelPrefix + slug }
	for _, c := range []struct{ model, display, tier, category, want string }{
		{m("kimi-k3"), "Kimi K3", "standard", "input", "3"},
		{m("kimi-k3"), "Kimi K3", "standard", "cache_read", "0.3"},
		{m("kimi-k3"), "Kimi K3", "standard", "output", "15"},
		{m("kimi-k3"), "Kimi K3", "priority", "input", "3.75"},
		{m("kimi-k3"), "Kimi K3", "spot", "output", "7.5"},
		{m("kimi-k3"), "", "fast-standard", "input", "4.5"},
		{m("kimi-k3"), "", "us-standard", "output", "22.5"},
		{m("kimi-k3p1-pro"), "", "ultra-fast-standard", "input", "5"},
		{m("deepseek-v4p1-flash-1017"), "", "flex-spot", "cache_read", "0.0015"},
		{m("nemotron-3-ultra-nvfp4"), "", "standard", "input", "0.6"},
		{m("glm-5p3-flash"), "", "specialized-standard", "input", "0.15"},
		{m("rune"), "", "standard", "output", "0"},
		{m("qwen3-embedding-8b"), "", "standard", "input", "0.1"},
		{m("qwen3-embedding-8b"), "", "standard", "output", "0"},
	} {
		if got := price(t, fireworksRate(t, page.rates, c.model, c.display, c.tier, c.category)); got != c.want {
			t.Errorf("%s %s %s = %s, want %s", c.model, c.tier, c.category, got, c.want)
		}
	}
	if r := fireworksRate(t, page.rates, m("inkling-2-small"), "", "spot", "input"); r.Available {
		t.Error("a tier marked — is not available")
	}
	if r := fireworksRate(t, page.rates, m("kimi-k3"), "", "fast-priority", "input"); r.Available {
		t.Error("Kimi K3 Fast has no priority tier")
	}
	// Bands name no model, so they price nothing.
	bands := 0
	for _, r := range page.rates {
		if r.rate.VendorID != seam.PricingSourceFireworks || r.rate.Currency != "USD" || r.rate.RateSource != fireworksRateSource {
			t.Fatalf("rate identity: %+v", r.rate)
		}
		if r.rate.VendorModelID == "" {
			bands++
		}
	}
	if bands != 5*2+2*2 {
		t.Errorf("unattached band rates = %d, want 14", bands)
	}
	// Every linked model has exactly one standard input row: variants never
	// collide with the base row a standard request is priced from.
	standard := map[string]int{}
	for _, r := range page.rates {
		if r.rate.VendorModelID != "" && r.rate.ServiceTier == "standard" && r.rate.Category == "input" {
			standard[r.rate.VendorModelID]++
		}
	}
	for model, n := range standard {
		if n != 1 {
			t.Errorf("%s has %d standard input rows", model, n)
		}
	}
}

func TestFireworksPageChangesFailLoudly(t *testing.T) {
	body := string(fireworksFixture(t))
	for name, changed := range map[string]string{
		"units":         strings.Replace(body, "US dollars", "euros", 1),
		"new table":     body + "\n| Model | Batch |\n| - | - |\n| x | \\$1 |\n",
		"price cell":    strings.Replace(body, `\$3.00 / \$0.30 / \$15.00 | \$3.75`, `\$3.00 / \$15.00 | \$3.75`, 1),
		"model cell":    strings.Replace(body, "[Kimi K3](https://app.fireworks.ai/models/fireworks/kimi-k3)", "Kimi K3", 1),
		"embed billing": strings.Replace(body, "Embeddings are billed only on input tokens", "Embeddings are billed", 1),
	} {
		if _, err := parseFireworksMarkdown([]byte(changed), time.Now()); err == nil {
			t.Errorf("%s: a changed page parsed", name)
		}
	}
}

// A request on a Fireworks model is priced from the snapshot like any other
// published vendor: input, cached input and output at the standard rate.
func TestFireworksQuote(t *testing.T) {
	store := fireworksStore(t)
	n := func(v int64) *int64 { return &v }
	quote, err := store.Quote(context.Background(), seam.PricingEstimateRequest{AttemptID: "a", AccountID: "acct", RouteInstanceID: "route",
		VendorID: "fireworks", VendorModelID: fireworksModelPrefix + "kimi-k3", ServiceTier: "standard", Kind: seam.PricingEstimatedAPI,
		UsageCoverage: "complete", Counters: seam.UsageCounters{InputTokens: n(1_000_000), CacheReadTokens: n(400_000), CacheWriteTokens: n(0), OutputTokens: n(100_000)}})
	if err != nil {
		t.Fatal(err)
	}
	// 600,000 × $3 + 400,000 × $0.30 + 100,000 × $15 per 1M = 1.80 + 0.12 + 1.50.
	if quote.Amount == nil || *quote.Amount != "3.42" || len(quote.MissingCategories) != 0 {
		t.Fatalf("quote = %v missing %v", quote.Amount, quote.MissingCategories)
	}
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

// A Fireworks account whose price source is the published page is valued
// from the Fireworks snapshot under the Fireworks identity. Typed rates
// published later replace the binding; a source pricing does not fetch
// withdraws the account's prices.
func TestCompatAccountPricedByPublishedFireworksSource(t *testing.T) {
	store := fireworksStore(t)
	ctx := context.Background()
	store.PublishCompatSource("acct-fw", "fireworks")
	for model, want := range map[string]string{
		fireworksModelPrefix + "qwen3-embedding-8b": "0.2",  // 2M × $0.10 + 0.5M × $0
		fireworksModelPrefix + "kimi-k3":            "13.5", // 2M × $3 + 0.5M × $15
	} {
		got, err := store.Estimate(ctx, compatRequest("acct-fw", model))
		if err != nil {
			t.Fatal(err)
		}
		if got.Coverage != "complete" || got.Amount == nil || *got.Amount != want || got.VendorID != "fireworks" {
			t.Fatalf("%s: coverage %q amount %v vendor %q, want %s from fireworks", model, got.Coverage, got.Amount, got.VendorID, want)
		}
	}
	if got, _ := store.Quote(ctx, compatRequest("acct-other", fireworksModelPrefix+"kimi-k3")); got.Coverage == "complete" {
		t.Fatal("an account with no binding borrowed the published price")
	}
	store.PublishCompatRates("acct-fw", seam.CompatRateSourceOperator, []seam.CompatModelRate{{Model: seam.CompatEveryModel, InputPerMillion: "1", OutputPerMillion: "1"}})
	if got, _ := store.Quote(ctx, compatRequest("acct-fw", fireworksModelPrefix+"kimi-k3")); got.Amount == nil || *got.Amount != "2.5" {
		t.Fatalf("typed rates after the binding: %v", got.Amount)
	}
	store.PublishCompatSource("acct-fw", "not-a-source")
	if _, bound := store.CompatSource(seam.PricingVendorForCompatAccount("acct-fw")); bound {
		t.Fatal("an unknown source was bound")
	}
	if got, _ := store.Quote(ctx, compatRequest("acct-fw", fireworksModelPrefix+"kimi-k3")); got.Coverage == "complete" {
		t.Fatal("an unknown source left the account priced")
	}
}

// A Fireworks request as an OpenAI-format host reports it: input, cache read
// and output, and no cache-write count. Fireworks has no cache-write price, so
// the input is priced in full. Counters are those of the 2026-12-12 21:10 PST
// compatibility probe (deepseek-v4p1-flash: 275 in, 0 cached, 3 out), which
// was recorded as $0.0000036, output only, before this rule.
func TestFireworksPricesInputWithoutACacheWriteCount(t *testing.T) {
	store := fireworksStore(t)
	store.PublishCompatSource("acct-fw", "fireworks")
	n := func(v int64) *int64 { return &v }
	request := compatRequest("acct-fw", fireworksModelPrefix+"deepseek-v4p1-flash")
	request.Counters = seam.UsageCounters{InputTokens: n(275), CacheReadTokens: n(0), OutputTokens: n(3)}
	got, err := store.Estimate(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	// 275 × $0.30/M + 3 × $1.20/M = $0.0000825 + $0.0000036
	if got.Coverage != "complete" || got.Amount == nil || *got.Amount != "0.0000861" {
		t.Fatalf("coverage %q amount %v missing %v, want complete 0.0000861", got.Coverage, got.Amount, got.MissingCategories)
	}
}

// Every model ID Fireworks' mode pages list (snapshots in testdata, fetched
// 2026-12-12) has an available standard rate for each category. These are the
// IDs that select Spot, Fast, Ultra-fast or Flex without a service_tier
// parameter, plus the base IDs they stand beside.
func TestFireworksModeIDsPriceEveryPublishedID(t *testing.T) {
	page, err := parseSource(context.Background(), "fireworks", fireworksFixture(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	standard := map[string]int{}
	for _, r := range page.rates {
		if r.rate.ServiceTier == "standard" && r.rate.Available {
			standard[r.rate.VendorModelID]++
		}
	}
	id := regexp.MustCompile("`(accounts/fireworks/(?:models|routers)/[a-z0-9.-]+)`")
	checked := 0
	for _, name := range []string{"testdata/fireworks_spot_serverless.md", "testdata/fireworks_serverless_modes.md"} {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range id.FindAllStringSubmatch(string(body), -1) {
			checked++
			if standard[m[1]] != len(fireworksTierCategories) {
				t.Errorf("%s (%s): %d available standard rates, want %d", m[1], name, standard[m[1]], len(fireworksTierCategories))
			}
		}
	}
	if checked < 30 {
		t.Fatalf("checked %d published IDs; the snapshots no longer list them", checked)
	}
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
