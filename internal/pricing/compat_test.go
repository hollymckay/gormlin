package pricing

import (
	"context"
	"math/big"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func compatRequest(account, model string) seam.PricingEstimateRequest {
	n := func(v int64) *int64 { return &v }
	return seam.PricingEstimateRequest{AttemptID: seam.OpaqueID("attempt-" + account + model), AccountID: seam.OpaqueID(account),
		RouteInstanceID: "route-1", VendorID: seam.PricingVendorForCompatAccount(account), VendorModelID: model,
		Kind: seam.PricingEstimatedAPI, ServiceTier: "standard", UsageCoverage: "complete",
		Counters: seam.UsageCounters{InputTokens: n(2000000), OutputTokens: n(500000), CacheReadTokens: n(0), CacheWriteTokens: n(0)}}
}

// A published account rate prices exactly; an account with no rate stays
// unpriced rather than borrowing another account's price for the same model.
func TestCompatRatesPriceByAccountAndUnpricedStaysUnpriced(t *testing.T) {
	s := NewStore(nil, nil, nil)
	s.PublishCompatRates("acct-or", seam.CompatRateSourceListing, []seam.CompatModelRate{
		{Model: "meta/llama", InputPerMillion: "0.15", OutputPerMillion: "0.60"}})
	got, err := s.Estimate(context.Background(), compatRequest("acct-or", "meta/llama"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Coverage != "complete" || got.Amount == nil {
		t.Fatalf("priced estimate = coverage %q amount %v, want complete", got.Coverage, got.Amount)
	}
	if want, _ := new(big.Rat).SetString("0.60"); func() bool { have, ok := new(big.Rat).SetString(*got.Amount); return !ok || have.Cmp(want) != 0 }() {
		t.Fatalf("amount = %s, want 0.60 (2M in * 0.15 + 0.5M out * 0.60)", *got.Amount)
	}
	other, err := s.Estimate(context.Background(), compatRequest("acct-fw", "meta/llama"))
	if err != nil {
		t.Fatal(err)
	}
	if other.Coverage != "unpriced" || other.Amount != nil {
		t.Fatalf("an account with no stated rate was priced: coverage %q amount %v", other.Coverage, other.Amount)
	}
	missing, err := s.Estimate(context.Background(), compatRequest("acct-or", "not/listed"))
	if err != nil {
		t.Fatal(err)
	}
	if missing.Coverage == "complete" {
		t.Fatalf("a model with no listed rate was priced complete")
	}
}

// A typed price is one rate for every model of the account (seam.CompatEveryModel):
// any model of that account is priced from it, no other account is.
func TestCompatTypedPricePricesEveryModelOfItsAccountOnly(t *testing.T) {
	s := NewStore(nil, nil, nil)
	s.PublishCompatRates("acct-typed", seam.CompatRateSourceOperator, []seam.CompatModelRate{
		{Model: seam.CompatEveryModel, InputPerMillion: "0.15", OutputPerMillion: "0.60"}})
	for _, model := range []string{"meta/llama", "never/listed"} {
		got, err := s.Estimate(context.Background(), compatRequest("acct-typed", model))
		if err != nil || got.Coverage != "complete" || got.Amount == nil || *got.Amount != "0.6" {
			t.Fatalf("%s: coverage %q amount %v err %v, want 0.6 complete", model, got.Coverage, got.Amount, err)
		}
	}
	if other, _ := s.Estimate(context.Background(), compatRequest("acct-other", "meta/llama")); other.Coverage == "complete" {
		t.Fatal("a typed price priced another account")
	}
	s.PublishCompatRates("acct-zero", seam.CompatRateSourceOperator, []seam.CompatModelRate{
		{Model: seam.CompatEveryModel, InputPerMillion: "0", OutputPerMillion: "0"}})
	if zero, _ := s.Estimate(context.Background(), compatRequest("acct-zero", "any/model")); zero.Coverage != "complete" || zero.Amount == nil || *zero.Amount != "0" {
		t.Fatalf("a typed 0 values a request at 0, complete: %+v", zero)
	}
}

// A model's own typed row prices it ahead of the account-wide row, and with no
// account-wide row a model without its own row is unpriced, never $0.
func TestCompatModelRowBeatsEveryModelRow(t *testing.T) {
	s := NewStore(nil, nil, nil)
	s.PublishCompatRates("acct-table", seam.CompatRateSourceOperator, []seam.CompatModelRate{
		{Model: seam.CompatEveryModel, InputPerMillion: "0", OutputPerMillion: "0"},
		{Model: "accounts/fireworks/models/kimi", InputPerMillion: "0.15", OutputPerMillion: "0.60"}})
	got, err := s.Estimate(context.Background(), compatRequest("acct-table", "accounts/fireworks/models/kimi"))
	if err != nil || got.Coverage != "complete" || got.Amount == nil || *got.Amount != "0.6" {
		t.Fatalf("model row: coverage %q amount %v err %v, want 0.6 complete", got.Coverage, got.Amount, err)
	}
	if rest, _ := s.Estimate(context.Background(), compatRequest("acct-table", "other/model")); rest.Coverage != "complete" || rest.Amount == nil || *rest.Amount != "0" {
		t.Fatalf("account-wide row: %+v, want 0 complete", rest)
	}
	s.PublishCompatRates("acct-rows", seam.CompatRateSourceOperator, []seam.CompatModelRate{
		{Model: "accounts/fireworks/models/kimi", InputPerMillion: "0.15", OutputPerMillion: "0.60"}})
	if priced, _ := s.Estimate(context.Background(), compatRequest("acct-rows", "accounts/fireworks/models/kimi")); priced.Coverage != "complete" {
		t.Fatalf("listed row not priced: %+v", priced)
	}
	if un, _ := s.Estimate(context.Background(), compatRequest("acct-rows", "other/model")); un.Coverage == "complete" || un.Amount != nil {
		t.Fatalf("model without a row: coverage %q amount %v, want no amount", un.Coverage, un.Amount)
	}
}
