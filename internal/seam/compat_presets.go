package seam

// CompatPresetsSchema is the read of the OpenAI-compatible host presets: the
// registration form's starting values. compatdialect.Presets owns the data; the
// page never keeps its own copy.
const CompatPresetsSchema = "gormlin.compat-presets.v1"

// CompatPresetsRequest carries no page input.
type CompatPresetsRequest struct{}

// CompatPreset prefills one host kind in the registration form.
// ReadsPriceList is whether Gormlin reads prices from this kind's model
// listing: only then does the form offer the host's own price list.
// PublishedPrices is whether Gormlin tracks the kind's published price page:
// only then does the form offer it.
type CompatPreset struct {
	Kind            CompatHostKind    `json:"kind"`
	Label           string            `json:"label"`
	BaseURL         string            `json:"base_url"`
	PriceSource     CompatPriceSource `json:"price_source"`
	ReadsPriceList  bool              `json:"reads_price_list"`
	PublishedPrices bool              `json:"published_prices"`
}

// CompatPresetsReply lists the presets in the order the form offers them.
type CompatPresetsReply struct {
	SchemaVersion string         `json:"schema_version"`
	Presets       []CompatPreset `json:"presets"`
}
