package pricing

import (
	"sort"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type calculated struct {
	components []seam.PricingComponent
	missing    []string
	subtotal   *string
	currency   *string
	complete   bool
	hasValued  bool
	// band is the receipt's band: that of the request it was decided from;
	// basis and bandInput say what decided it and that request's input size.
	band      requestBand
	basis     string
	bandInput *int64
	// partBand is the band of the request share being priced now (add).
	partBand   requestBand
	ratePeriod string
}

func calculate(request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot) calculated {
	result := calculated{components: make([]seam.PricingComponent, 0), missing: make([]string, 0)}
	if request.Kind != seam.PricingAPIEquivalent && request.Kind != seam.PricingEstimatedAPI {
		result.missing = append(result.missing, "unsupported_estimate_kind")
		return result
	}
	if request.VendorID == "ollama" && request.IntendedClass == "local" {
		zero := "0"
		result.subtotal, result.currency, result.complete, result.hasValued = &zero, stringPtr("USD"), true, true
		result.components = append(result.components, seam.PricingComponent{Category: "local_inference", Amount: &zero, Currency: "USD", Coverage: "complete", Reason: "local inference", RateBasis: "local inference"})
		return result
	}
	if snapshot == nil {
		result.missing = append(result.missing, "no_successful_pricing_snapshot")
		result.components = unpricedComponents(request, "no_successful_pricing_snapshot")
		return result
	}
	result.subtotal = stringPtr("0")
	if request.VendorID != snapshot.VendorID || request.VendorModelID == "" {
		result.missing = append(result.missing, "exact_model_identity_unavailable")
		result.components = unpricedComponents(request, "exact_model_identity_unavailable")
		return result
	}
	if request.ModelObservationID != "" { /* exact tuple is checked against rows below */
	}
	plan := planBands(request, snapshot)
	result.band, result.basis, result.bandInput = plan.band, plan.basis, plan.decidedFrom
	result.missing = append(result.missing, plan.missing...)
	if request.VendorID == "ollama" {
		var reason string
		result.ratePeriod, reason = ollamaRatePeriod(request, snapshot)
		if reason != "" {
			result.missing = append(result.missing, reason)
		}
	}
	for _, part := range plan.parts {
		result.partBand = part.band
		result.addCounters(part.request, snapshot, part.images)
	}
	if request.UsageCoverage != "complete" {
		result.missing = append(result.missing, "usage_coverage_"+coverageToken(request.UsageCoverage))
	}
	result.missing = uniqueSorted(result.missing)
	if !result.hasValued {
		result.subtotal = nil
		result.currency = nil
	}
	result.complete = len(result.missing) == 0
	return result
}

// addCounters prices one request share's counters in c.partBand. images is
// true for the one share the turn's generated images are priced with.
func (c *calculated) addCounters(request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot, images bool) {
	result := c
	input := request.Counters.InputTokens
	output := request.Counters.OutputTokens
	for _, count := range []*int64{input, output, request.Counters.CacheReadTokens, request.Counters.CacheWriteTokens, request.CacheWrite5mTokens, request.CacheWrite1hTokens} {
		if count != nil && *count < 0 {
			result.missing = append(result.missing, "negative_usage_count")
		}
	}
	if input == nil {
		result.missing = append(result.missing, "input_tokens_unobserved")
	}
	if output == nil {
		result.missing = append(result.missing, "output_tokens_unobserved")
	}
	if request.VendorID == "anthropic" && request.Counters.CacheWriteTokens != nil && request.CacheWrite5mTokens != nil && request.CacheWrite1hTokens != nil {
		writes, ok := checkedTokenSum(*request.CacheWrite5mTokens, *request.CacheWrite1hTokens)
		if !ok || writes != *request.Counters.CacheWriteTokens {
			result.missing = append(result.missing, "cache_write_duration_counts_disagree")
		}
	}
	if input != nil && *input > 0 {
		cacheRead := request.Counters.CacheReadTokens
		if cacheRead == nil {
			result.missing = append(result.missing, "cache_read_tokens_unobserved")
		}
		write5, write1 := request.CacheWrite5mTokens, request.CacheWrite1hTokens
		if request.VendorID == "anthropic" {
			if request.Counters.CacheWriteTokens != nil && *request.Counters.CacheWriteTokens > 0 && (write5 == nil || write1 == nil) {
				result.missing = append(result.missing, "cache_write_duration_unobserved")
			}
			if request.Counters.CacheWriteTokens == nil && (write5 == nil || write1 == nil) {
				result.missing = append(result.missing, "cache_write_duration_unobserved")
			}
		} else if !cacheWritesUnbilled(request.VendorID) && request.Counters.CacheWriteTokens == nil {
			result.missing = append(result.missing, "cache_write_tokens_unobserved")
		}
	}
	var regularInput *int64
	if input != nil && *input >= 0 {
		if *input == 0 {
			regularInput = intPtr(0)
			if positive(request.Counters.CacheReadTokens) || positive(request.Counters.CacheWriteTokens) || positive(request.CacheWrite5mTokens) || positive(request.CacheWrite1hTokens) {
				result.missing = append(result.missing, "cache_counts_exceed_input")
			}
		} else if request.Counters.CacheReadTokens != nil {
			writesKnown := false
			writeCount := int64(0)
			if request.VendorID == "anthropic" && request.CacheWrite5mTokens != nil && request.CacheWrite1hTokens != nil {
				var ok bool
				writeCount, ok = checkedTokenSum(*request.CacheWrite5mTokens, *request.CacheWrite1hTokens)
				writesKnown = ok
			}
			if request.VendorID != "anthropic" && request.Counters.CacheWriteTokens != nil {
				if !cacheWritesUnbilled(request.VendorID) {
					writesKnown = true
					writeCount = *request.Counters.CacheWriteTokens
				}
			}
			if cacheWritesUnbilled(request.VendorID) {
				writesKnown = true
			}
			if writesKnown {
				used, ok := checkedTokenSum(*request.Counters.CacheReadTokens, writeCount)
				if ok && used <= *input {
					regularInput = intPtr(*input - used)
				} else {
					result.missing = append(result.missing, "cache_counts_exceed_or_overflow_input")
				}
			}
		}
		if regularInput == nil {
			result.missing = append(result.missing, "input_cache_breakdown_unobserved")
		}
	}
	if input != nil || snapshot != nil {
		result.add(request, snapshot, "input", regularInput)
		if request.Counters.CacheReadTokens != nil {
			result.add(request, snapshot, "cache_read", request.Counters.CacheReadTokens)
		}
		if request.VendorID == "anthropic" {
			if request.CacheWrite5mTokens != nil {
				result.add(request, snapshot, "cache_write_5m", request.CacheWrite5mTokens)
			}
			if request.CacheWrite1hTokens != nil {
				result.add(request, snapshot, "cache_write_1h", request.CacheWrite1hTokens)
			}
		} else if !cacheWritesUnbilled(request.VendorID) && request.Counters.CacheWriteTokens != nil {
			result.add(request, snapshot, "cache_write", request.Counters.CacheWriteTokens)
		}
	}
	if !images {
		result.add(request, snapshot, "output", output)
		return
	}
	result.add(request, snapshot, "output", result.textOutput(request, output))
	result.addGeneratedImages(request, snapshot)
}

func (c *calculated) add(request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot, category string, count *int64) {
	component := seam.PricingComponent{Category: category, ObservedTokens: count, Coverage: "unpriced"}
	componentBand(&component, c.partBand)
	if request.VendorID == "ollama" {
		component.RatePeriod = c.ratePeriod
		component.RateBasis = ollamaCategoryBasis(category)
	}
	if count == nil || *count < 0 {
		component.Reason = "usage_count_unobserved"
		c.missing = append(c.missing, category+"_usage_unobserved")
		c.components = append(c.components, component)
		return
	}
	if *count == 0 {
		component.Coverage = "complete"
		component.Amount = stringPtr("0")
		component.Currency = snapshot.Currency
		c.hasValued = true
		if c.currency == nil {
			c.currency = stringPtr(snapshot.Currency)
		}
		c.components = append(c.components, component)
		return
	}
	rate, reason := selectRate(request, snapshot, category, c.partBand)
	if rate == nil {
		component.Reason = reason
		c.missing = append(c.missing, category+"_"+reason)
		c.components = append(c.components, component)
		return
	}
	component.RateSource, component.RateSourceURL = rateSourceOf(rate, snapshot)
	component.RatePeriod = rate.RatePeriod
	component.PricePerMillion = rate.PricePerMillion
	component.Currency = rate.Currency
	amount, err := moneyAmount(*rate.PricePerMillion, *count)
	if err != nil {
		component.Reason = "published_rate_unparseable"
		c.missing = append(c.missing, category+"_published_rate_unparseable")
		c.components = append(c.components, component)
		return
	}
	component.Amount = &amount
	component.Coverage = "complete"
	c.hasValued = true
	c.components = append(c.components, component)
	if c.currency == nil {
		c.currency = stringPtr(rate.Currency)
	} else if *c.currency != rate.Currency {
		c.missing = append(c.missing, "mixed_currency")
	}
	if c.subtotal == nil {
		c.subtotal = stringPtr(amount)
	} else if *c.currency == rate.Currency {
		sum, ok := addMoney(*c.subtotal, amount)
		if ok {
			c.subtotal = &sum
		} else {
			c.missing = append(c.missing, "amount_overflow_or_invalid")
		}
	}
}

func stringPtr(v string) *string { return &v }
func coverageToken(v string) string {
	if v == "" {
		return "unreported"
	}
	return strings.NewReplacer(" ", "_", "-", "_").Replace(v)
}
func uniqueSorted(in []string) []string {
	m := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !m[v] {
			m[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}
func unpricedComponents(request seam.PricingEstimateRequest, reason string) []seam.PricingComponent {
	out := []seam.PricingComponent{{Category: "input", ObservedTokens: request.Counters.InputTokens, Coverage: "unpriced", Reason: reason}, {Category: "output", ObservedTokens: request.Counters.OutputTokens, Coverage: "unpriced", Reason: reason}}
	return out
}
func intPtr(v int64) *int64 { return &v }

func positive(value *int64) bool { return value != nil && *value > 0 }

func checkedTokenSum(a, b int64) (int64, bool) {
	if a < 0 || b < 0 || b > int64(^uint64(0)>>1)-a {
		return 0, false
	}
	return a + b, true
}

// cacheWritesUnbilled reports a published source whose prices have no
// cache-write category, so a request's input splits into regular and
// cache-read tokens without a cache-write count: Ollama, and Fireworks (each
// tier cell on its page is input / cached input / output). An OpenAI-format
// host reports no cache-write count, so requiring one left every Fireworks
// request's input unpriced. Cost: if Fireworks starts billing cache writes,
// its page gains a column, the parser fails loudly
// (TestFireworksPageChangesFailLoudly), and this entry must be revisited.
func cacheWritesUnbilled(vendorID string) bool {
	return vendorID == "ollama" || vendorID == "fireworks"
}
