package providerhost

import (
	"sync"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// CompatRateHub carries an account's rates to the pricing authority: from its
// settings when its route is prepared, and from its model listing when that is
// read. The host prepares routes before pricing opens, so until a publisher is
// attached the hub keeps each account's latest rates and hands them over on
// Set; a price the settings state is in pricing from the start.
type CompatRateHub struct {
	mu     sync.Mutex
	target seam.CompatRatePublisher
	held   map[string]compatPublication
}

type compatPublication struct {
	source string
	rates  []seam.CompatModelRate
}

// Set attaches the pricing authority and hands it every account's latest
// rates published before it was attached.
func (h *CompatRateHub) Set(p seam.CompatRatePublisher) {
	if h == nil || p == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.target = p
	for account, publication := range h.held {
		p.PublishCompatRates(account, publication.source, publication.rates)
	}
	h.held = nil
}

// deliver sends one account's rates on, or keeps them until a publisher is
// attached. Order is kept: a later publication replaces an earlier one.
func (h *CompatRateHub) deliver(accountID, source string, rates []seam.CompatModelRate) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.target != nil {
		h.target.PublishCompatRates(accountID, source, rates)
		return
	}
	if h.held == nil {
		h.held = map[string]compatPublication{}
	}
	h.held[accountID] = compatPublication{source: source, rates: rates}
}

// publish turns one listing into rates according to the account price source:
// listing uses each model's own listed price, operator is the typed pair for
// every model of the account (seam.CompatEveryModel), unpriced withdraws the
// previous rates with an empty publication. count is how many of the listed
// models are priced.
func (h *CompatRateHub) publish(accountID string, settings providerconfig.CompatSettings, models []seam.ProviderModel) (source string, count int) {
	if h == nil {
		return "", 0
	}
	var rates []seam.CompatModelRate
	switch settings.PriceSource {
	case compatdialect.PriceListing:
		source = seam.CompatRateSourceListing
		for _, m := range models {
			if m.ListedPrice != nil {
				rates = append(rates, seam.CompatModelRate{Model: m.ID, InputPerMillion: m.ListedPrice.InputPerMillion, OutputPerMillion: m.ListedPrice.OutputPerMillion})
			}
		}
		count = len(rates)
	case compatdialect.PriceOperator:
		source, rates = seam.CompatRateSourceOperator, operatorRates(settings)
		count = operatorPricedCount(settings, models)
	default:
		source = "unpriced"
	}
	h.deliver(accountID, source, rates)
	return source, count
}

// publishSettled publishes what an account's settings alone state, with no
// listing: a typed price for every model, or no price. A host price list is
// stated only by its listing, so nothing is published for it here.
func (h *CompatRateHub) publishSettled(accountID string, settings providerconfig.CompatSettings) (source, models string, published bool) {
	if h == nil {
		return "", "", false
	}
	switch settings.PriceSource {
	case compatdialect.PriceOperator:
		h.deliver(accountID, seam.CompatRateSourceOperator, operatorRates(settings))
		models = "all"
		if settings.OperatorPrice == nil {
			models = "listed_rows"
		}
		return seam.CompatRateSourceOperator, models, true
	case compatdialect.PriceUnpriced:
		h.deliver(accountID, "unpriced", nil)
		return "unpriced", "none", true
	}
	return "", "", false
}

// operatorRates is the typed price table: the account-wide row as
// seam.CompatEveryModel, then one row per model. Pricing prefers a model's own
// row; a model with neither is unpriced.
func operatorRates(settings providerconfig.CompatSettings) []seam.CompatModelRate {
	rates := make([]seam.CompatModelRate, 0, 1+len(settings.ModelPrices))
	if settings.OperatorPrice != nil {
		rates = append(rates, seam.CompatModelRate{Model: seam.CompatEveryModel, InputPerMillion: settings.OperatorPrice.InputPerMillion,
			OutputPerMillion: settings.OperatorPrice.OutputPerMillion})
	}
	for model, price := range settings.ModelPrices {
		rates = append(rates, seam.CompatModelRate{Model: model, InputPerMillion: price.InputPerMillion, OutputPerMillion: price.OutputPerMillion})
	}
	if len(rates) == 0 {
		return nil
	}
	return rates
}

// operatorPricedCount is how many listed models the typed table prices: all of
// them when it has an account-wide row, otherwise those with their own row.
func operatorPricedCount(settings providerconfig.CompatSettings, models []seam.ProviderModel) int {
	if settings.OperatorPrice != nil {
		return len(models)
	}
	n := 0
	for _, m := range models {
		if _, ok := settings.ModelPrices[m.ID]; ok {
			n++
		}
	}
	return n
}
