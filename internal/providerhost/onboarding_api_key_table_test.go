package providerhost

import (
	"testing"

	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// The provider-to-route-and-origin table is a shared wire contract
// (onboarding api-key): a wrong row would pin a pasted
// credential to another vendor's route or origin. This covers every provider in
// the closed set, including the 2026-09-21 widening, and the refusal to guess an
// origin for an unregistered route.
func TestAPIKeyRouteAndBase(t *testing.T) {
	want := map[seam.APIKeyProvider]struct{ route, base string }{
		seam.APIKeyProviderOpenAI:                     {providerconfig.RouteTypeOpenAIAPIHTTP, "https://api.openai.com"},
		seam.APIKeyProviderAnthropic:                  {providerconfig.RouteTypeAnthropicAPIMessages, "https://api.anthropic.com"},
		seam.APIKeyProviderGemini:                     {providerconfig.RouteTypeGeminiAPIGenerateContent, "https://generativelanguage.googleapis.com"},
		seam.APIKeyProviderOllama:                     {providerconfig.RouteTypeOllamaSubscriptionCloudHTTP, "https://ollama.com"},
		seam.APIKeyProviderAnthropicSubscriptionToken: {providerconfig.RouteTypeAnthropicSubscriptionMessages, "https://api.anthropic.com"},
	}
	for _, provider := range seam.AllAPIKeyProviders() {
		if provider == seam.APIKeyProviderOpenAICompat {
			// The compat route has no fixed origin: the operator names the host,
			// so nothing may guess one.
			route, ok := apiKeyRoute(provider)
			if !ok || route != providerconfig.RouteTypeOpenAICompatHTTP {
				t.Fatalf("compat provider resolved route %q ok=%v", route, ok)
			}
			if base, baseOK := apiKeyBase(route); baseOK || base != "" {
				t.Fatalf("compat route resolved a fixed origin %q", base)
			}
			continue
		}
		expected, known := want[provider]
		if !known {
			t.Fatalf("provider %q is in the closed set but this table has no row for it", provider)
		}
		route, ok := apiKeyRoute(provider)
		if !ok || route != expected.route {
			t.Fatalf("provider %q resolved route %q ok=%v, want %q", provider, route, ok, expected.route)
		}
		base, baseOK := apiKeyBase(route)
		if !baseOK || base != expected.base {
			t.Fatalf("route %q resolved base %q ok=%v, want %q", route, base, baseOK, expected.base)
		}
	}
	if _, ok := apiKeyRoute(seam.APIKeyProvider("not-a-provider")); ok {
		t.Fatal("an unregistered provider resolved a route")
	}
	if base, ok := apiKeyBase("RT-NOT-REGISTERED"); ok || base != "" {
		t.Fatalf("an unregistered route resolved base %q ok=%v, want no origin", base, ok)
	}
}
