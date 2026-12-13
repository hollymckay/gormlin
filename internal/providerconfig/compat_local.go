package providerconfig

import (
	"net"
	"net/url"
	"strings"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// What an OpenAI-compatible account states about price (CompatAccountListing).
const (
	CompatListingNotRead  = "not_read"
	CompatListingNoPrices = "no_prices"
	CompatListingPrices   = "prices"
)

// Where an OpenAI-compatible route's base URL host is.
const (
	CompatHostLoopback = "loopback"
	CompatHostRemote   = "remote"
)

// CompatClassDecision is the billing class requests to one OpenAI-compatible
// route carry and the facts it was decided from. It names no URL.
type CompatClassDecision struct {
	Class     string
	HostClass string
	Listing   string
	Cause     string
}

// LogAttrs are the decision's fields for a log line.
func (d CompatClassDecision) LogAttrs() []any {
	return []any{"host_class", d.HostClass, "listing", d.Listing, "intended_class", d.Class, "class_cause", d.Cause}
}

// CompatRequestClass is the one rule for the billing class of a request to an
// OpenAI-compatible route. The only reason a model has no price is that it
// runs on this computer: a host on this computer (a loopback base URL) whose
// account states no price for any model is a server running the model on the
// person's own hardware, so its requests are local. A host on this computer
// that does state a price (a proxy in front of a paid API) stays metered and
// is priced from what it states. A host anywhere else keeps its lane's class
// whatever it lists. listing is CompatAccountListing's answer for the route.
// The saved lane keeps its class; only the requests change.
func CompatRequestClass(laneClass string, settings CompatSettings, listing string) CompatClassDecision {
	d := CompatClassDecision{Class: laneClass, HostClass: CompatHostRemote, Listing: listing}
	d.HostClass = CompatHostClass(settings.BaseURL)
	switch {
	case laneClass != BillingMeteredAPI:
		d.Cause = "lane_not_metered"
	case d.HostClass != CompatHostLoopback:
		d.Cause = "host_not_on_this_computer"
	case listing == CompatListingPrices:
		d.Cause = "account_states_prices"
	case listing != CompatListingNoPrices:
		d.Cause = "listing_not_read"
	default:
		d.Class, d.Cause = BillingLocal, "host_on_this_computer_states_no_price"
	}
	return d
}

// CompatAccountListing is what an account states about price. Its settings
// settle it when they can: a price the operator typed is a price for every
// listed model, and a price source of unpriced, or a listing no price is read
// from (CompatListingStatesPrices), states none. Otherwise it is the last
// listing read for the route (read says whether one was): prices when any
// model in it states a rate. Before that listing is read the answer is
// not_read and the route stays metered, so a paid proxy is never counted free
// for want of its listing.
func CompatAccountListing(settings CompatSettings, models []seam.ProviderModel, read bool) string {
	switch {
	case settings.PriceSource == compatdialect.PriceOperator, settings.PriceSource == compatdialect.PricePublished:
		return CompatListingPrices
	case !CompatListingStatesPrices(settings):
		return CompatListingNoPrices
	case !read:
		return CompatListingNotRead
	}
	for _, model := range models {
		if model.ListedPrice != nil {
			return CompatListingPrices
		}
	}
	return CompatListingNoPrices
}

// CompatListingStatesPrices says whether an account's listing is read for
// prices: only when its price source is the listing and its host kind is the
// one whose listing documents prices (compatdialect.ListingStatesPrices).
// Listing decoding reads a model's price under this rule and no other.
func CompatListingStatesPrices(settings CompatSettings) bool {
	return settings.PriceSource == compatdialect.PriceListing && compatdialect.ListingStatesPrices(settings.HostKind)
}

// CompatClassPossible says whether class is one CompatRequestClass can give a
// request on this route: its lane's own class, or the class it gives when the
// account states no price. What a listing states is not saved, so a recorded
// request or a ceiling's saved scope is checked against both.
func CompatClassPossible(laneClass string, settings CompatSettings, class string) bool {
	return class == laneClass || class == CompatRequestClass(laneClass, settings, CompatAccountListing(settings, nil, true)).Class
}

// CompatHostClass names where a base URL's host is: CompatHostLoopback on
// this computer, CompatHostRemote anywhere else. It is the log and wire word
// for CompatHostOnThisComputer.
func CompatHostClass(baseURL string) string {
	if CompatHostOnThisComputer(baseURL) {
		return CompatHostLoopback
	}
	return CompatHostRemote
}

// CompatHostOnThisComputer decides by the base URL's host name alone, with no
// lookup: localhost or a name ending in .localhost, an address in
// 127.0.0.0/8, or ::1. A LAN address or a name that happens to resolve to this
// computer is not on it. The registration form mirrors this rule
// (frontend/src/bridge/compatHostPlace.ts); testdata/compat_on_this_computer.json
// is the table both are checked against.
func CompatHostOnThisComputer(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
