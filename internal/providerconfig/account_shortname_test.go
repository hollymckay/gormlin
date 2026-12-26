package providerconfig

// Value-level cover for account shortnames: every account gets one without
// anybody typing it, an operator's own word wins, and one shortname always names
// exactly one account.

import (
	"testing"
)

func shortnameGraph(routes ...Route) Desired {
	desired := Desired{SchemaVersion: SchemaVersion,
		Vendors: []Vendor{{ID: "anthropic", Label: "Anthropic", Enabled: true},
			{ID: "openai", Label: "OpenAI", Enabled: true}}}
	for _, route := range routes {
		desired.Accounts = append(desired.Accounts, Account{ID: route.AccountID, VendorID: "anthropic",
			Label: "Account " + route.AccountID, Enabled: true})
		desired.Routes = append(desired.Routes, route)
	}
	return desired
}

func route(accountID, routeTypeID string) Route {
	return Route{ID: "route-" + accountID, AccountID: accountID, TypeID: routeTypeID,
		CredentialID: "cred-" + accountID, Enabled: true}
}

// The project lead's case, 2026-09-21 15:38: "multiple logins for the same path". Both
// accounts get a usable, distinct name and neither enrollment is refused.
func TestTwoLoginsOnTheSamePathGetDistinctDerivedShortnames(t *testing.T) {
	desired := shortnameGraph(route("acct-1", RouteTypeAnthropicSubscriptionMessages),
		route("acct-2", RouteTypeAnthropicSubscriptionMessages),
		route("acct-3", RouteTypeAnthropicSubscriptionMessages))
	names := AccountShortnames(desired)
	if names["acct-1"] != "Claude · subscription" || names["acct-2"] != "Claude · subscription · connection 2" ||
		names["acct-3"] != "Claude · subscription · connection 3" {
		t.Fatalf("derived names collided or drifted: %v", names)
	}
}
