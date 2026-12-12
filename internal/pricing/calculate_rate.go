package pricing

import (
	"sort"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// Rate sources a receipt can name. An empty snapshot field is the HTML page.
const (
	rateSourcePage     = "published_page"
	rateSourceMarkdown = "published_page_markdown"
)

// selectRate returns the one published rate for the category in the band of
// the request the tokens belong to (matched on band.input, that request's own
// size), or the named reason no price applies.
func selectRate(request seam.PricingEstimateRequest, snapshot *seam.PricingSnapshot, category string, band requestBand) (*seam.PricingRate, string) {
	if band.name == bandInputUnobserved {
		return nil, "context_band_unresolved_input_tokens_unobserved"
	}
	var total int64
	if band.input != nil {
		total = *band.input
	}
	period := ""
	if request.VendorID == "ollama" {
		var reason string
		period, reason = ollamaRatePeriod(request, snapshot)
		if reason != "" {
			return nil, reason
		}
	}
	var found *seam.PricingRate
	count := 0
	counted := map[string]bool{}
	exceeded, unbounded, unresolved := false, false, false
	for i := range snapshot.Rates {
		rate := &snapshot.Rates[i]
		if rate.Category != category || !rateMatchesRequest(rate, request) {
			continue
		}
		if compatEveryModelRate(rate, request) && compatModelRowExists(snapshot, request, category) {
			continue
		}
		if period != "" && rate.RatePeriod != period {
			continue
		}
		if rate.ContextBand == bandUnresolved {
			unresolved = true
			continue
		}
		if rate.ContextBand != "" && rate.ContextMinInclusive == nil && rate.ContextMaxExclusive == nil {
			if rate.ContextBand == bandUnresolved {
				unresolved = true
			} else {
				unbounded = true
			}
			continue
		}
		if rate.ContextMinInclusive != nil && total < *rate.ContextMinInclusive {
			continue
		}
		if rate.ContextMaxExclusive != nil && total >= *rate.ContextMaxExclusive {
			exceeded = true
			continue
		}
		if cell := ollamaCell(rate); cell != "" {
			if counted[cell] {
				continue
			}
			counted[cell] = true
		}
		found = rate
		count++
	}
	switch {
	case unresolved:
		return nil, "context_split_unresolved"
	case count > 1:
		return nil, "applicable_context_band_ambiguous"
	case count == 0 && exceeded:
		return nil, "long_context_rate_unavailable"
	case count == 0 && unresolved:
		return nil, "context_split_unresolved"
	case count == 0 && unbounded:
		return nil, "context_threshold_unpublished"
	case count == 0:
		return nil, "applicable_published_rate_unavailable"
	}
	if band.documentedOnly && band.name == bandLong && found.ContextBand == "" {
		return nil, "long_context_band_missing_from_snapshot"
	}
	if !found.Available || found.PricePerMillion == nil {
		if found.ContextBand == bandLong {
			return nil, "long_context_rate_not_published"
		}
		return nil, "category_not_priced"
	}
	return found, ""
}

// rateSourceOf names where the applied price was read.
func rateSourceOf(rate *seam.PricingRate, snapshot *seam.PricingSnapshot) (string, string) {
	source, url := rate.RateSource, rate.RateSourceURL
	if source == "" {
		source = rateSourcePage
	}
	if url == "" {
		url = snapshot.SourceURL
	}
	return source, url
}

// componentBand stamps the request's band onto one receipt component.
func componentBand(component *seam.PricingComponent, band requestBand) {
	component.ContextBand = band.name
	if band.threshold != nil {
		v := *band.threshold
		component.ContextThresholdTokens = &v
	}
}

// applyBandReceipt copies the band, what decided it and the request size it
// was decided from, and the applied sources onto the estimate so one glance
// at the receipt says how it was priced.
func applyBandReceipt(result *seam.PricingEstimate, calc calculated) {
	result.ContextBand = calc.band.name
	result.ContextAboveThreshold = calc.band.above
	if calc.band.threshold != nil {
		v := *calc.band.threshold
		result.ContextThresholdTokens = &v
	}
	result.ContextBandBasis = calc.basis
	if calc.basis != "" && calc.bandInput != nil {
		v := *calc.bandInput
		result.ContextBandRequestInputTokens = &v
	}
	sources := map[string]bool{}
	for _, component := range calc.components {
		if component.RateSource != "" {
			sources[component.RateSource] = true
		}
	}
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	switch len(names) {
	case 0:
	case 1:
		result.RateSource = names[0]
	default:
		result.RateSource = "mixed"
	}
}
