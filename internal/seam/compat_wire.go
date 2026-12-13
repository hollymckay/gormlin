package seam

// Closed vocabularies of the OpenAI-compatible provider wire (connect block,
// route view, dialect probe). internal/provider/compatdialect owns the
// behavior behind them; these are the names that cross the bridge.

// CompatHostKind is a registered OpenAI-format host preset.
type CompatHostKind string

const (
	CompatHostOpenRouter CompatHostKind = "openrouter"
	CompatHostFireworks  CompatHostKind = "fireworks"
	CompatHostCustom     CompatHostKind = "custom"
)

// CompatPriceSource says who states a model's rate: the host's listing, the
// operator, the host's published price page, or nobody.
type CompatPriceSource string

const (
	CompatPriceListing  CompatPriceSource = "listing"
	CompatPriceOperator CompatPriceSource = "operator"
	CompatPriceUnpriced CompatPriceSource = "unpriced"
	// CompatPricePublished prices the account from its host's published price
	// page (Fireworks), tracked in pricing as its own source.
	CompatPricePublished CompatPriceSource = "published"
)

// CompatDialectName names one dialect field a probe can observe.
type CompatDialectName string

const (
	CompatDialectModelListing      CompatDialectName = "model_listing"
	CompatDialectToolCalling       CompatDialectName = "tool_calling"
	CompatDialectStreamUsage       CompatDialectName = "stream_usage"
	CompatDialectReasoningField    CompatDialectName = "reasoning_field"
	CompatDialectTokenLimitParam   CompatDialectName = "token_limit_param"
	CompatDialectRequireParameters CompatDialectName = "require_parameters"
)

// CompatDialectState says whether a dialect value was declared, observed or is
// unknown. A field the probe could not observe is unknown, never a guess.
type CompatDialectState string

const (
	CompatDialectDeclared CompatDialectState = "declared"
	CompatDialectObserved CompatDialectState = "observed"
	CompatDialectUnknown  CompatDialectState = "unknown"
)
