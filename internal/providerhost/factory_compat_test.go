package providerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/provideractivation"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

type bearerForTest struct{}

func (bearerForTest) ReferenceID() seam.CredentialReferenceID { return "ref-1" }
func (bearerForTest) Generation() int64                       { return 1 }
func (bearerForTest) AuthClass() seam.AuthClass               { return seam.AuthClassAPIKey }
func (bearerForTest) Apply(r *http.Request) error {
	r.Header.Set("Authorization", "Bearer sk-test-secret")
	return nil
}

type capturedRates struct {
	mu     sync.Mutex
	source string
	rates  []seam.CompatModelRate
}

func (c *capturedRates) PublishCompatRates(_ string, source string, rates []seam.CompatModelRate) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.source, c.rates = source, rates
}

func (c *capturedRates) PublishCompatSource(_ string, vendor string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.source, c.rates = seam.CompatRateSourcePublished+":"+vendor, nil
}

// The factory builds a compat route from stored settings, lists the host's
// models with the account key, sends the stated rates to pricing and hands out
// one adapter per binding: the account to listing to price path, end to end.
func TestCompatRouteFactoryListsPricesAndServesBindings(t *testing.T) {
	var logs bytes.Buffer
	var sawAuth, sawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth, sawPath = r.Header.Get("Authorization"), r.URL.Path
		_, _ = w.Write([]byte(`{"data":[{"id":"meta-llama/llama-3.3-70b","name":"Llama","created":1730000000,"context_length":131072,
		"pricing":{"prompt":"0.00000015","completion":"0.0000006"},"supported_parameters":["tools","reasoning"]},
		{"id":"openrouter/auto","name":"Auto","created":1720000000,"context_length":200000}]}`))
	}))
	defer srv.Close()
	settings := providerconfig.CompatSettings{SchemaVersion: providerconfig.SchemaVersion, BaseURL: srv.URL + "/api/v1", DisplayName: "OpenRouter",
		HostKind: compatdialect.KindOpenRouter, PriceSource: compatdialect.PriceListing, Dialect: compatdialect.Dialect{}.Normalize()}
	raw, _ := json.Marshal(settings)
	hub := &CompatRateHub{}
	got := &capturedRates{}
	hub.Set(got)
	f := &routeFactory{log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), compatRates: hub,
		definitions: func() []seam.ToolDefinition { return nil }}
	binding := seam.BindingCoordinate{ModelBindingID: "bind-1", AccountID: "acct-1", RouteInstanceID: "route-1",
		RouteTypeID: providerconfig.RouteTypeOpenAICompatHTTP, VendorModelID: "meta-llama/llama-3.3-70b",
		ExecutionMode: seam.ExecutionModeOrdinary, RouteGeneration: 3}
	prepared, err := f.buildCompatHTTP(context.Background(), provideractivation.RoutePreparation{
		Route:      providerconfig.Route{ID: "route-1", AccountID: "acct-1", TypeID: providerconfig.RouteTypeOpenAICompatHTTP, Settings: raw},
		Generation: 3, Bindings: []seam.BindingCoordinate{binding}})
	if err != nil {
		t.Fatalf("buildCompatHTTP: %v", err)
	}
	defer prepared.Close(context.Background())
	if adapter, ok := prepared.Adapters["bind-1"]; !ok || adapter.BindingID() != "bind-1" {
		t.Fatalf("adapters = %v, want one adapter for bind-1", prepared.Adapters)
	}
	list, err := prepared.DiscoverModels(context.Background(), bearerForTest{})
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if sawPath != "/api/v1/models" || sawAuth != "Bearer sk-test-secret" {
		t.Fatalf("host saw %s with auth %q", sawPath, sawAuth)
	}
	if len(list.Models) != 2 || list.Models[0].ListedPrice == nil || list.Models[0].ListedPrice.InputPerMillion != "0.15" {
		t.Fatalf("listing = %+v", list.Models)
	}
	if got.source != seam.CompatRateSourceListing || len(got.rates) != 1 || got.rates[0].Model != "meta-llama/llama-3.3-70b" || got.rates[0].OutputPerMillion != "0.6" {
		t.Fatalf("published %q %+v, want only the model the host priced", got.source, got.rates)
	}
	if !strings.Contains(logs.String(), "priced_models=1 unpriced_models=1") {
		t.Fatalf("listing receipt does not name the priced and unpriced counts: %s", logs.String())
	}
	if strings.Contains(logs.String(), "sk-test-secret") {
		t.Fatal("the key reached the log")
	}
}

// The class requests to a localhost host carry is logged at INFO when the
// route is prepared, when its listing settles it and when the listing changes
// it, naming where the host is but never its URL.
func TestCompatRouteRequestClassIsLoggedAsTheListingChanges(t *testing.T) {
	var logs bytes.Buffer
	priced := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		price := ""
		if priced {
			price = `,"pricing":{"prompt":"0.000001","completion":"0.000002"}`
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-8b","name":"Qwen"` + price + `}]}`))
	}))
	defer srv.Close()
	settings := providerconfig.CompatSettings{SchemaVersion: providerconfig.SchemaVersion, BaseURL: srv.URL + "/v1", DisplayName: "Local proxy",
		HostKind: compatdialect.KindOpenRouter, PriceSource: compatdialect.PriceListing, Dialect: compatdialect.Dialect{}.Normalize()}
	raw, _ := json.Marshal(settings)
	f := &routeFactory{log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), compatRates: &CompatRateHub{},
		definitions: func() []seam.ToolDefinition { return nil }}
	prepared, err := f.buildCompatHTTP(context.Background(), provideractivation.RoutePreparation{
		Route:      providerconfig.Route{ID: "route-1", AccountID: "acct-1", TypeID: providerconfig.RouteTypeOpenAICompatHTTP, Settings: raw},
		Generation: 1})
	if err != nil {
		t.Fatalf("buildCompatHTTP: %v", err)
	}
	defer prepared.Close(context.Background())
	for _, p := range []bool{false, true, false} {
		priced = p
		if _, err := prepared.DiscoverModels(context.Background(), bearerForTest{}); err != nil {
			t.Fatalf("DiscoverModels: %v", err)
		}
	}
	var lines []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "request class") && strings.Contains(line, "level=INFO") {
			lines = append(lines, line)
		}
	}
	t.Log(strings.Join(lines, "\n"))
	want := []string{"listing=not_read intended_class=metered-api", "listing=no_prices intended_class=local", "listing=prices intended_class=metered-api", "listing=no_prices intended_class=local"}
	if len(lines) != len(want) {
		t.Fatalf("want %d INFO class lines, got %d:\n%s", len(want), len(lines), strings.Join(lines, "\n"))
	}
	for i, line := range lines {
		if !strings.Contains(line, want[i]) || !strings.Contains(line, "host_class=loopback") || !strings.Contains(line, "route_instance_id=route-1") {
			t.Fatalf("line %d: want %q on a loopback route: %s", i, want[i], line)
		}
	}
	if strings.Contains(strings.Join(lines, "\n"), strings.TrimPrefix(srv.URL, "http://")) {
		t.Fatal("a class line carries the base URL's host")
	}
}

func TestCompatRouteFactoryRefusesBadSettings(t *testing.T) {
	f := &routeFactory{log: slog.Default()}
	_, err := f.buildCompatHTTP(context.Background(), provideractivation.RoutePreparation{
		Route: providerconfig.Route{ID: "r", AccountID: "a", TypeID: providerconfig.RouteTypeOpenAICompatHTTP, Settings: []byte(`{"schema_version":1,"base_url":"http://example.com/v1"}`)}})
	if err == nil {
		t.Fatal("route with settings that fail validation was built")
	}
}
