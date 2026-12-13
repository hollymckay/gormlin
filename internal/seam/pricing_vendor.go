package seam

const (
	ProviderVendorAnthropic = "VENDOR-ANTHROPIC"
	ProviderVendorOpenAI    = "VENDOR-OPENAI"
	ProviderVendorGemini    = "VENDOR-GEMINI"
	ProviderVendorOllama    = "VENDOR-OLLAMA"
	// ProviderVendorOpenAICompat is the one generic vendor of every
	// OpenAI-format host account; the host label lives on the account.
	ProviderVendorOpenAICompat = "VENDOR-OPENAI-COMPAT"
	PricingSourceOpenAICompat  = "openai-compat"
	PricingSourceAnthropic     = "anthropic"
	PricingSourceOpenAI        = "openai"
	PricingSourceGemini        = "gemini"
	PricingSourceOllama        = "ollama"
	// PricingSourceFireworks is Fireworks' published serverless price page.
	// Fireworks accounts are OpenAI-compatible accounts; one whose price
	// source is the published page is priced from this source.
	PricingSourceFireworks = "fireworks"
)

// PricingSourceVendorID maps exact provider vendor identity to one supported
// published pricing source. It does not transform or infer model identities.
func PricingSourceVendorID(providerVendorID string) (string, bool) {
	switch providerVendorID {
	case ProviderVendorAnthropic, PricingSourceAnthropic:
		return PricingSourceAnthropic, true
	case ProviderVendorOpenAI, PricingSourceOpenAI:
		return PricingSourceOpenAI, true
	case ProviderVendorGemini, PricingSourceGemini:
		return PricingSourceGemini, true
	case ProviderVendorOpenAICompat, PricingSourceOpenAICompat:
		return PricingSourceOpenAICompat, true
	case ProviderVendorOllama, PricingSourceOllama:
		return PricingSourceOllama, true
	case PricingSourceFireworks:
		return PricingSourceFireworks, true
	default:
		return "", false
	}
}
