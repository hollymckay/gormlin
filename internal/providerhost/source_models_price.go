package providerhost

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// ModelRateQuoter prices a request that has not happened against the pricing
// catalog (pricing.Store.Quote), the authority Auto's route costs also read.
type ModelRateQuoter interface {
	Quote(context.Context, seam.PricingEstimateRequest) (seam.PricingEstimate, error)
}

// WithModelRates lets the Chat model menu show the vendor's published rate for
// a model whose own listing states none: every vendor Gormlin reads a published
// price page for (Anthropic, OpenAI, Gemini, Ollama, and an OpenAI-compatible
// Fireworks account priced by its page). Any other OpenAI-compatible host
// states its rates in its listing. The rate is read through the same Quote as
// route costs: nothing is copied.
func WithModelRates(quoter ModelRateQuoter) SourceModelsOption {
	return func(c *SourceModelsCommand) {
		if c != nil && quoter != nil {
			c.rates = quoter
		}
	}
}

// catalogRateSample is a small token count so the quote lands in the short-
// context band; the per-million rate is read from the priced components.
const catalogRateSample = int64(1000)

// withCatalogRates returns models with ListedPrice filled from the published
// rates where the listing stated none. A route whose requests are local runs
// on the operator's own computer and charges nothing, so its models are priced
// at zero: a route type that declares the local billing class, or an
// OpenAI-compatible host on this computer that states no price. A model with no published rate is left
// without a price and the cause is logged; the picker then says unpriced.
func (c *SourceModelsCommand) withCatalogRates(ctx context.Context, route SourceModelsAccountRoute, models []seam.ProviderModel) []seam.ProviderModel {
	out := make([]seam.ProviderModel, len(models))
	copy(out, models)
	if descriptor, known := providerconfig.DefaultRegistry().Lookup(route.RouteTypeID); known && descriptor.IntendedBillingClass == providerconfig.BillingLocal {
		for i := range out {
			out[i].ListedPrice = &seam.ModelListedPrice{InputPerMillion: "0", OutputPerMillion: "0"}
		}
		return out
	}
	// An OpenAI-compatible host on this computer that states no price runs
	// its models here too (providerconfig.CompatRequestClass): zero, as above.
	if route.Compat != nil {
		decision := providerconfig.CompatRequestClass(route.LaneClass, *route.Compat, providerconfig.CompatAccountListing(*route.Compat, models, true))
		c.log.Debug("source models openai-compatible request class", append([]any{"module", "providerhost", "account_id", route.AccountID,
			"route_instance_id", route.RouteInstanceID}, decision.LogAttrs()...)...)
		if decision.Class == providerconfig.BillingLocal {
			for i := range out {
				out[i].ListedPrice = &seam.ModelListedPrice{InputPerMillion: "0", OutputPerMillion: "0"}
			}
			return out
		}
	}
	vendor, ok := seam.PricingSourceVendorID(route.VendorID)
	if ok && vendor == seam.PricingSourceOpenAICompat {
		// A host priced by its published page (Fireworks) is quoted under
		// the account's identity, which pricing resolves to that page's
		// snapshot; any other host states its rates in its listing.
		if route.Compat == nil || route.Compat.PriceSource != compatdialect.PricePublished {
			return models
		}
		vendor = seam.PricingVendorForCompatAccount(route.AccountID)
	}
	if c.rates == nil || !ok {
		return models
	}
	priced, missing := 0, 0
	for i := range out {
		if out[i].ListedPrice != nil {
			continue
		}
		in, outRate, cause := c.catalogRate(ctx, route, vendor, out[i].ID)
		if cause != "" {
			missing++
			c.log.Debug("source models catalog rate unavailable", "module", "providerhost", "account_id", route.AccountID,
				"route_instance_id", route.RouteInstanceID, "model", out[i].ID, "cause", cause)
			continue
		}
		out[i].ListedPrice = &seam.ModelListedPrice{InputPerMillion: in, OutputPerMillion: outRate}
		priced++
	}
	c.log.Log(ctx, slog.LevelDebug, "source models catalog rates", "module", "providerhost", "account_id", route.AccountID,
		"route_instance_id", route.RouteInstanceID, "vendor", vendor, "priced", priced, "unpriced", missing)
	return out
}

func (c *SourceModelsCommand) catalogRate(ctx context.Context, route SourceModelsAccountRoute, vendor, model string) (string, string, string) {
	zero, n := int64(0), catalogRateSample
	// A vendor with peak and off-peak rates (Ollama) is quoted at the rate in effect now.
	at := c.now()
	quote, err := c.rates.Quote(ctx, seam.PricingEstimateRequest{AttemptID: "model-menu-rate", AccountID: seam.OpaqueID(route.AccountID),
		RouteInstanceID: seam.OpaqueID(route.RouteInstanceID), RouteTypeID: seam.OpaqueID(route.RouteTypeID), RouteGeneration: route.RouteGeneration,
		VendorID: vendor, VendorModelID: model, AttemptedAt: &at, Kind: seam.PricingEstimatedAPI, ServiceTier: "standard", ServiceTierBasis: "model_menu_list_rate",
		Counters: seam.UsageCounters{InputTokens: &n, OutputTokens: &n, CacheReadTokens: &zero, CacheWriteTokens: &zero,
			CacheWrite5mTokens: &zero, CacheWrite1hTokens: &zero}, CacheWrite5mTokens: &zero, CacheWrite1hTokens: &zero, UsageCoverage: "complete"})
	if err != nil {
		return "", "", "pricing_quote_failed"
	}
	in, out := "", ""
	for _, comp := range quote.Components {
		if comp.PricePerMillion == nil || *comp.PricePerMillion == "" {
			continue
		}
		switch comp.Category {
		case "input":
			in = *comp.PricePerMillion
		case "output":
			out = *comp.PricePerMillion
		}
	}
	if in == "" || out == "" {
		cause := "pricing_rate_missing"
		if len(quote.MissingCategories) > 0 {
			cause += ":" + quote.MissingCategories[0]
		}
		return "", "", cause
	}
	return in, out, ""
}
