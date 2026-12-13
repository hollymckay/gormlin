package providerhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// An account saved before the price rule, at a host that is not on this
// computer with no price, still loads, publishes and is shown; the log names
// it once. Setting no price on it is refused with the rule's sentence; a typed
// 0 is accepted, changes only the price, and gives the route a new generation.
func TestSavedRemoteHostWithoutPriceLoadsWarnsAndTakesAPrice(t *testing.T) {
	h := launchCompatPriceHost(t)
	_, before := h.compatView(t)
	h.saveSettingsDirectly(t, map[string]any{"base_url": "https://0.0.0.0:1/v1", "price_source": compatdialect.PriceUnpriced})
	view, generation := h.compatView(t)
	if view.OnThisComputer || view.PriceSource != seam.CompatPriceUnpriced || generation <= before {
		t.Fatalf("saved remote host without a price: view %+v generation %d (was %d)", view, generation, before)
	}
	if cause, ok := routePublished(h.resources.Runtime.Diagnostics(), h.route); !ok {
		t.Fatalf("a saved remote host without a price must still publish: %s", cause)
	}
	warned := h.logs.lines("openai-compat account has no price")
	if len(warned) != 1 || !strings.Contains(warned[0], "level=WARN") || !strings.Contains(warned[0], "account_id="+h.account) ||
		!strings.Contains(warned[0], "route_instance_id="+h.route) || !strings.Contains(warned[0], "host_class=remote") || strings.Contains(warned[0], "0.0.0.0") {
		t.Fatalf("one WARN naming the account, route and host class, never the URL: %q", warned)
	}

	_, err := h.setPrice(seam.CompatPriceUnpriced, "", "")
	var typed seam.TypedError
	if !errors.As(err, &typed) || typed.Message != providerconfig.CompatPriceRequiredMessage {
		t.Fatalf("no price for a host off this computer must be refused with the rule's sentence: %v", err)
	}
	if again, _ := h.compatView(t); again.PriceSource != seam.CompatPriceUnpriced {
		t.Fatalf("a refused price changed the account: %+v", again)
	}

	reply, err := h.setPrice(seam.CompatPriceOperator, "0", "0")
	if err != nil || reply.Action != seam.ProviderAccountSetPrice {
		t.Fatalf("a typed price of 0 is a price: %+v %v", reply, err)
	}
	after, afterGeneration := h.compatView(t)
	if after.PriceSource != seam.CompatPriceOperator || after.OperatorInputPerMillion != "0" || after.OperatorOutputPerMillion != "0" ||
		after.BaseURL != view.BaseURL || after.DisplayName != view.DisplayName || len(after.Dialect) != len(view.Dialect) || afterGeneration <= generation {
		t.Fatalf("set_price must change only the price and prepare a new generation: %+v generation %d", after, afterGeneration)
	}
	receipts := h.logs.lines("openai-compat account price set")
	if len(receipts) != 1 || !strings.Contains(receipts[0], "previous_price_source=unpriced") || !strings.Contains(receipts[0], "price_source=operator") ||
		!strings.Contains(receipts[0], "route_instance_id="+h.route) || strings.Contains(receipts[0], "0.0.0.0") {
		t.Fatalf("the receipt names the account, route and both price sources, never the URL: %q", receipts)
	}
	if len(h.logs.lines("openai-compat account has no price")) != 1 {
		t.Fatal("the warning is written once per account")
	}
	t.Log(warned[0])
	t.Log(receipts[0])
}

// On a host on this computer, a typed price of 0 set on the running account is
// the price of its next request: complete, valued at 0, never a missing price.
func TestTypedZeroPriceValuesTheNextRequestAtZero(t *testing.T) {
	h := launchCompatPriceHost(t)
	if _, reason := h.quote("test/model-a"); reason == "" {
		t.Fatalf("an account with no price must not be priced: %q", reason)
	}
	listed := h.listings.Load()
	if _, err := h.setPrice(seam.CompatPriceOperator, "0", "0"); err != nil {
		t.Fatalf("set price: %v", err)
	}
	if h.listings.Load() != listed {
		t.Fatal("a typed price needed a model listing")
	}
	estimate, reason := h.quote("test/model-a")
	if reason != "" || estimate.Amount == nil || *estimate.Amount != "0" || estimate.Coverage != "complete" {
		t.Fatalf("a typed 0 values the next request at 0, complete: amount=%v coverage=%q reason=%q", estimate.Amount, estimate.Coverage, reason)
	}
	valued := h.value(t, "test/model-a")
	if valued.State != seam.UsageValuationEstimated || valued.Estimate == nil || valued.Estimate.Amount == nil || *valued.Estimate.Amount != "0" || valued.Estimate.Coverage != "complete" {
		t.Fatalf("a recorded request at a typed 0 is valued at 0, complete: %+v", valued)
	}
	if lines := h.logs.lines("openai-compat account price set"); len(lines) != 1 || !strings.Contains(lines[0], "price_listing=not_needed") || !strings.Contains(lines[0], "host_class=loopback") {
		t.Fatalf("the receipt says no listing was needed for a typed price: %q", lines)
	}
	// No price is allowed again for a host on this computer, and withdraws the rates.
	if _, err := h.setPrice(seam.CompatPriceUnpriced, "", ""); err != nil {
		t.Fatalf("a host on this computer may have no price: %v", err)
	}
	if _, reason := h.quote("test/model-a"); reason == "" {
		t.Fatal("after No price the account's rates are withdrawn")
	}
}

// Connecting a host and enrolling its route are new saves: a host that is not
// on this computer is refused with no price, in the rule's sentence, before
// anything is contacted; one on this computer is not, and a typed 0 is a price.
func TestNewCompatSaveNeedsAPriceOffThisComputer(t *testing.T) {
	remote := &seam.CompatConnect{BaseURL: "https://api.example.com/v1", HostKind: compatdialect.KindCustom, DisplayName: "Remote", PriceSource: compatdialect.PriceUnpriced}
	for name, c := range map[string]*seam.CompatConnect{
		"remote, no price":           remote,
		"remote preset, no price":    {BaseURL: "https://api.fireworks.ai/inference/v1", HostKind: compatdialect.KindFireworks, DisplayName: "Fireworks", PriceSource: compatdialect.PriceUnpriced},
		"remote, unreadable listing": {BaseURL: "https://api.fireworks.ai/inference/v1", HostKind: compatdialect.KindFireworks, DisplayName: "Fireworks", PriceSource: compatdialect.PriceListing},
	} {
		_, err := compatConnectSettings(c)
		var typed seam.TypedError
		if !errors.As(err, &typed) || typed.Message != providerconfig.CompatPriceRequiredMessage {
			t.Errorf("%s: connect = %v, want the rule's sentence", name, err)
		}
	}
	for name, c := range map[string]*seam.CompatConnect{
		"local, no price":   {BaseURL: "http://localhost:1234/v1", HostKind: compatdialect.KindCustom, DisplayName: "LM Studio", PriceSource: compatdialect.PriceUnpriced},
		"remote, typed 0":   {BaseURL: "https://api.example.com/v1", HostKind: compatdialect.KindCustom, DisplayName: "Free", PriceSource: compatdialect.PriceOperator, OperatorInputPerMillion: "0", OperatorOutputPerMillion: "0"},
		"OpenRouter prices": {BaseURL: "https://openrouter.ai/api/v1", HostKind: compatdialect.KindOpenRouter, DisplayName: "OpenRouter", PriceSource: compatdialect.PriceListing},
	} {
		if _, err := compatConnectSettings(c); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	// An enrollment that carries remote settings with no price, however built, is refused at the enrollment gate.
	settings := providerconfig.CompatSettings{SchemaVersion: providerconfig.SchemaVersion, BaseURL: remote.BaseURL, DisplayName: remote.DisplayName,
		HostKind: string(remote.HostKind), PriceSource: string(remote.PriceSource), Dialect: compatdialect.Dialect{}.Normalize()}
	enrollment := compatEnrollment(t, &seam.CompatConnect{BaseURL: remote.BaseURL, HostKind: remote.HostKind, DisplayName: remote.DisplayName,
		PriceSource: compatdialect.PriceOperator, OperatorInputPerMillion: "0", OperatorOutputPerMillion: "0"})
	if err := ValidateProviderRouteEnrollment(enrollment); err != nil {
		t.Fatalf("a remote host with a typed 0 enrolls: %v", err)
	}
	enrollment.RouteSettings = compatSettingsJSON(settings)
	var typed seam.TypedError
	if err := ValidateProviderRouteEnrollment(enrollment); !errors.As(err, &typed) || typed.Message != providerconfig.CompatPriceRequiredMessage {
		t.Fatalf("enrollment of a remote host with no price = %v, want the rule's sentence", err)
	}
}

// The price fields travel only on set_price, and the typed prices exactly with
// the operator source.
func TestAccountPriceFieldsAreExact(t *testing.T) {
	ok := seam.ProviderAccountUpdate{Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPriceOperator, OperatorInputPerMillion: "0", OperatorOutputPerMillion: "0"}
	if err := validateAccountPriceFields(ok, 0); err != nil {
		t.Fatalf("operator 0/0: %v", err)
	}
	for name, bad := range map[string]seam.ProviderAccountUpdate{
		"no source":               {Action: seam.ProviderAccountSetPrice},
		"unknown source":          {Action: seam.ProviderAccountSetPrice, PriceSource: "guess"},
		"operator without prices": {Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPriceOperator},
		"operator with one price": {Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPriceOperator, OperatorInputPerMillion: "1"},
		"prices without operator": {Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPriceListing, OperatorInputPerMillion: "1", OperatorOutputPerMillion: "1"},
		"price on another action": {Action: seam.ProviderAccountDisable, PriceSource: seam.CompatPriceOperator},
		"model on set_price":      {Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPriceListing, Model: "m"},
	} {
		if validateAccountPriceFields(bad, 0) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if validateAccountPriceFields(ok, 3) == nil {
		t.Error("a secret on set_price was accepted")
	}
}

// Routes are prepared before pricing opens: what the settings state is kept
// until pricing attaches and handed over then, and a later publication wins.
func TestCompatRatesPublishedBeforePricingOpensAreHandedOver(t *testing.T) {
	hub := &CompatRateHub{}
	typed := providerconfig.CompatSettings{PriceSource: compatdialect.PriceOperator, OperatorPrice: &providerconfig.OperatorPrice{InputPerMillion: "1", OutputPerMillion: "2"}}
	if _, models, ok := hub.publishSettled("acct-typed", typed); !ok || models != "all" {
		t.Fatalf("a typed price is published from the settings: %q %v", models, ok)
	}
	if _, _, ok := hub.publishSettled("acct-list", providerconfig.CompatSettings{PriceSource: compatdialect.PriceListing, HostKind: compatdialect.KindOpenRouter}); ok {
		t.Fatal("a host price list is stated only by its listing")
	}
	hub.publishSettled("acct-none", providerconfig.CompatSettings{PriceSource: compatdialect.PriceUnpriced})
	hub.publishSettled("acct-none", typed)
	got := map[string]string{}
	hub.Set(publisherFunc(func(account, source string, rates []seam.CompatModelRate) {
		got[account] = source
		if len(rates) != 1 || rates[0].Model != seam.CompatEveryModel || rates[0].InputPerMillion != "1" {
			t.Errorf("%s: rates %+v", account, rates)
		}
	}))
	if len(got) != 2 || got["acct-typed"] != seam.CompatRateSourceOperator || got["acct-none"] != seam.CompatRateSourceOperator {
		t.Fatalf("handed over %v", got)
	}
}

type publisherFunc func(account, source string, rates []seam.CompatModelRate)

func (f publisherFunc) PublishCompatRates(account, source string, rates []seam.CompatModelRate) {
	f(account, source, rates)
}

func (f publisherFunc) PublishCompatSource(account, vendor string) {
	f(account, seam.CompatRateSourcePublished+":"+vendor, nil)
}

// A Fireworks account priced by its published page is bound to the Fireworks
// source from its settings alone, before and after pricing opens; only a host
// kind with a tracked page may save that source.
func TestCompatPublishedPriceSourceBindsTheHostPage(t *testing.T) {
	fireworks := providerconfig.CompatSettings{PriceSource: compatdialect.PricePublished, HostKind: compatdialect.KindFireworks}
	hub := &CompatRateHub{}
	if source, vendor, ok := hub.publishSettled("acct-fw", fireworks); !ok || source != seam.CompatRateSourcePublished || vendor != "fireworks" {
		t.Fatalf("publishSettled = %q %q %v", source, vendor, ok)
	}
	got := map[string]string{}
	hub.Set(publisherFunc(func(account, source string, _ []seam.CompatModelRate) { got[account] = source }))
	hub.publish("acct-fw2", fireworks, nil)
	want := seam.CompatRateSourcePublished + ":fireworks"
	if got["acct-fw"] != want || got["acct-fw2"] != want {
		t.Fatalf("handed over %v", got)
	}
	if validateAccountPriceFields(seam.ProviderAccountUpdate{Action: seam.ProviderAccountSetPrice, PriceSource: seam.CompatPricePublished}, 0) != nil {
		t.Fatal("set_price published was refused")
	}
	if !providerconfig.CompatStatesPrice(fireworks) {
		t.Fatal("a published page does not state a price")
	}
	for kind, ok := range map[string]bool{compatdialect.KindFireworks: true, compatdialect.KindOpenRouter: false, compatdialect.KindCustom: false} {
		s := providerconfig.CompatSettings{SchemaVersion: providerconfig.SchemaVersion, BaseURL: "https://h.example/v1", DisplayName: "h", HostKind: kind, PriceSource: compatdialect.PricePublished}
		s.Dialect = s.Dialect.Normalize()
		if err := s.Validate(); (err == nil) != ok {
			t.Errorf("%s: published validate err %v, want ok=%v", kind, err, ok)
		}
	}
}
