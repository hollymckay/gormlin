package providerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/credentialauthority"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/pricing"
	"github.com/jeffpierce/gormlin/internal/provider/anthropic"
	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/usage"
	"github.com/jeffpierce/gormlin/internal/usagevaluation"
)

// The running host the price-rule tests drive (compat_price_rule_test.go).

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *lockedLog) lines(message string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			out = append(out, line)
		}
	}
	return out
}

// compatPriceHost is one running host with a compat account connected through
// the real connector at a server on this computer, its rates attached to a
// pricing store, and the account admin that sets its price.
type compatPriceHost struct {
	resources *Resources
	authority *config.Authority
	admin     seam.ProviderAccountAdmin
	endpoint  seam.SurfaceEndpoint
	prices    *pricing.Store
	logs      *lockedLog
	account   string
	route     string
	baseURL   string
	listings  *atomic.Int32
}

func launchCompatPriceHost(t *testing.T) *compatPriceHost {
	t.Helper()
	return launchCompatPriceHostServing(t, nil)
}

// launchCompatPriceHostServing is launchCompatPriceHost whose host also
// answers POST /v1/embeddings with embed, when it is set.
func launchCompatPriceHostServing(t *testing.T, embed http.HandlerFunc) *compatPriceHost {
	t.Helper()
	ctx := context.Background()
	listings := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if embed != nil && r.URL.Path == "/v1/embeddings" {
			embed(w, r)
			return
		}
		listings.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"test/model-a","object":"model"}]}`)
	}))
	t.Cleanup(server.Close)
	logs := &lockedLog{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	h, err := homes.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := config.OpenAuthorityWithOptions(ctx, h, config.Defaults(), config.InitialSeedOptions{}, log)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := Open(ctx, Options{Homes: h, Config: authority, FingerprintKey: credentialauthority.UnprotectedFingerprintProvider{},
		RequestCodec: compatRestartCodec{}, StreamCodec: anthropic.NewSSECodec(log), Usage: usage.NewStore(h, log), Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resources.Close(ctx) })
	if _, err := Bootstrap(ctx, resources, authority, BootstrapOptions{}); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	prices := pricing.NewStore(log, nil, nil)
	resources.CompatRates.Set(prices)
	endpoint := seam.SurfaceEndpoint{EndpointID: seam.NewOpaqueID(), PrincipalID: seam.NewOpaqueID(), HostID: seam.NewOpaqueID()}
	host := &compatPriceHost{resources: resources, authority: authority, admin: NewAccountAdmin(h, authority, resources, log), endpoint: endpoint,
		prices: prices, logs: logs, account: string(seam.NewOpaqueID()), route: string(seam.NewOpaqueID()), baseURL: server.URL + "/v1", listings: listings}
	connector := NewAPIKeyConnector(h, authority, resources, endpoint, log)
	t.Cleanup(connector.Close)
	request := seam.APIKeyConnectRequest{Action: "connect", CommandID: seam.NewOpaqueID(), Provider: seam.APIKeyProviderOpenAICompat,
		AccountID: host.account, AccountLabel: "Test host", AccountPurpose: "api", BillingLaneID: string(seam.NewOpaqueID()),
		BillingLaneLabel: "Test host", RouteInstanceID: host.route, RouteLabel: "Test host", CredentialSourceID: string(seam.NewOpaqueID()),
		CredentialReferenceID: string(seam.NewOpaqueID()),
		Compat:                &seam.CompatConnect{BaseURL: host.baseURL, HostKind: compatdialect.KindCustom, DisplayName: "Test host", PriceSource: compatdialect.PriceUnpriced}}
	operation, finish := connector.Track(request.CommandID)
	reply, err := connector.Connect(operation, request, []byte("placeholder-key"), nil)
	finish()
	if err != nil || reply.Status != "connected" {
		t.Fatalf("a host on this computer connects with no price: status=%q cause=%q err=%v", reply.Status, reply.Cause, err)
	}
	return host
}

// saveSettingsDirectly writes the route's settings as configuration saved
// before the price rule would hold them, bypassing every saving path's check.
func (h *compatPriceHost) saveSettingsDirectly(t *testing.T, patch map[string]any) {
	t.Helper()
	ctx := context.Background()
	snapshot, err := h.authority.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot.Config.Providers.DeepCopy()
	for i, route := range state.Desired.Routes {
		if route.ID != h.route {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal(route.Settings, &fields); err != nil {
			t.Fatal(err)
		}
		for key, value := range patch {
			fields[key] = value
		}
		state.Desired.Routes[i].Settings, _ = json.Marshal(fields)
	}
	snapshot.Config.Providers = &state
	command, err := buildNormalizedCommand(ctx, snapshot, h.resources.Credentials, seam.NewOpaqueID(), "gui", &h.endpoint)
	if err != nil {
		t.Fatalf("saved settings must be a valid provider graph: %v", err)
	}
	if _, err := h.resources.Activation.ApplyProviders(ctx, command); err != nil {
		t.Fatalf("saved settings must still apply: %v", err)
	}
}

func (h *compatPriceHost) compatView(t *testing.T) (seam.CompatRouteView, int) {
	t.Helper()
	topology, err := NewAdminReader(h.authority, h.resources).ReadProviderTopology(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range topology.Routes {
		if route.ID == h.route && route.Compat != nil {
			return *route.Compat, route.Generation
		}
	}
	t.Fatalf("the compat route is missing from the topology")
	return seam.CompatRouteView{}, 0
}

func (h *compatPriceHost) setPrice(source seam.CompatPriceSource, input, output string) (seam.ProviderAccountUpdateReply, error) {
	return h.admin.UpdateProviderAccount(context.Background(), seam.ProviderAccountUpdate{CommandID: seam.NewOpaqueID(), AccountID: h.account,
		Action: seam.ProviderAccountSetPrice, PriceSource: source, OperatorInputPerMillion: input, OperatorOutputPerMillion: output}, h.endpoint)
}

func (h *compatPriceHost) attempt(model string) seam.UsageAttemptView {
	at := time.Now().UTC()
	return seam.UsageAttemptView{Attribution: seam.UsageAttribution{AttemptID: seam.NewOpaqueID(),
		SelectedBinding: seam.BindingCoordinate{AccountID: seam.OpaqueID(h.account), RouteInstanceID: seam.OpaqueID(h.route), VendorModelID: model},
		Metadata:        seam.UsageBindingMetadata{VendorID: seam.ProviderVendorOpenAICompat, IntendedClass: string(seam.BillingClassMeteredAPI)}},
		Outcome: "completed", Coverage: "complete", EffectAt: &at, DispatchedAt: &at,
		Counters: seam.UsageCounters{InputTokens: int64p(2000000), OutputTokens: int64p(500000), CacheReadTokens: int64p(0), CacheWriteTokens: int64p(0)}}
}

// quote prices one request to the account's model the way a money ceiling
// asks before admission (usage valuation's Quote over the pricing store).
func (h *compatPriceHost) quote(model string) (seam.PricingEstimate, string) {
	return usagevaluation.New(nil, h.prices, "standard").Quote(context.Background(), h.attempt(model))
}

// value values one recorded request the way a money ceiling's summary does
// (usage valuation's ValueCapturedAttempts over the pricing store).
func (h *compatPriceHost) value(t *testing.T, model string) seam.UsageAttemptValuation {
	t.Helper()
	reply, err := usagevaluation.New(nil, h.prices, "standard").ValueCapturedAttempts(context.Background(), []seam.UsageAttemptView{h.attempt(model)})
	if err != nil || len(reply.Attempts) != 1 {
		t.Fatalf("valuation: %+v %v", reply, err)
	}
	return reply.Attempts[0]
}

func int64p(v int64) *int64 { return &v }
