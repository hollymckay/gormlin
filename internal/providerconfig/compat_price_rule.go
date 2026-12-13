package providerconfig

import (
	"errors"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
)

// The price rule for an OpenAI-compatible account: the only reason a model has
// no price is that it runs on this computer. A host anywhere else needs a
// price: the host's own price list where Gormlin reads one, or a price the
// person types, where 0 says the host is free.

// CompatPriceRequiredCause is the closed cause of a save refused by the rule.
const CompatPriceRequiredCause = "compat_price_required"

// CompatPriceRequiredMessage is the sentence the person reads when a save is
// refused by the rule. The registration form says the same before it sends.
const CompatPriceRequiredMessage = "A host that is not on this computer needs a price. Enter one, or 0 if it is free."

// ErrCompatPriceRequired is ValidateForSave's refusal under the rule.
var ErrCompatPriceRequired = errors.New(CompatPriceRequiredCause)

// CompatStatesPrice says whether an account's settings give its models a
// price: a price the operator typed (0 included), the host's published price
// page, or a listing whose prices Gormlin reads.
func CompatStatesPrice(settings CompatSettings) bool {
	return settings.PriceSource == compatdialect.PriceOperator || settings.PriceSource == compatdialect.PricePublished ||
		CompatListingStatesPrices(settings)
}

// CompatNeedsPrice says whether an account breaks the rule: a host that is not
// on this computer whose settings give no price. Its spending is not measured,
// and a money ceiling holds its requests.
func CompatNeedsPrice(settings CompatSettings) bool {
	return !CompatHostOnThisComputer(settings.BaseURL) && !CompatStatesPrice(settings)
}

// ValidateForSave is what new or changed OpenAI-compatible settings must meet
// before they are saved: Validate, then the price rule. Only the saving paths
// apply it (connecting a host, enrolling a route, setting an account's price).
// Reading saved settings (DecodeCompatSettings, and the provider graph
// validation through validateCompatSettings) does not, so configuration saved
// before the rule still starts, lists and sends; its account is warned about
// instead.
func (s CompatSettings) ValidateForSave() error {
	if err := s.Validate(); err != nil {
		return err
	}
	if CompatNeedsPrice(s) {
		return ErrCompatPriceRequired
	}
	return nil
}
