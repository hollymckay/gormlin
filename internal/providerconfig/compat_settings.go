package providerconfig

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
)

const (
	RouteTypeOpenAICompatHTTP = "RT-OPENAI-COMPAT-HTTP"
	VendorOpenAICompat        = "VENDOR-OPENAI-COMPAT"
)

// OperatorPrice is the account-wide rate the operator typed when the price
// source is "operator". Decimal strings in USD per million tokens.
type OperatorPrice struct {
	InputPerMillion  string `json:"input_per_million"`
	OutputPerMillion string `json:"output_per_million"`
}

// CompatSettings is the strict non-secret settings record of one
// RT-OPENAI-COMPAT-HTTP route instance. The base URL is stored exactly.
type CompatSettings struct {
	SchemaVersion int            `json:"schema_version"`
	BaseURL       string         `json:"base_url"`
	DisplayName   string         `json:"display_name"`
	HostKind      string         `json:"host_kind"`
	PriceSource   string         `json:"price_source"`
	OperatorPrice *OperatorPrice `json:"operator_price,omitempty"`
	// ModelPrices are typed prices for single models. A model's own row
	// prices it ahead of OperatorPrice, which prices every other model. A
	// model with neither is unpriced: its spend is not measured, never $0.
	ModelPrices map[string]OperatorPrice `json:"model_prices,omitempty"`
	Dialect     compatdialect.Dialect    `json:"dialect"`
}

// DecodeCompatSettings strictly decodes and validates a route's settings.
func DecodeCompatSettings(raw json.RawMessage) (CompatSettings, error) {
	var s CompatSettings
	if err := validateSettingsBytes(raw); err != nil {
		return s, err
	}
	if err := strictDecode(raw, &s); err != nil {
		return s, fmt.Errorf("openai-compat settings: %w", err)
	}
	s.Dialect = s.Dialect.Normalize()
	if err := s.Validate(); err != nil {
		return CompatSettings{}, err
	}
	return s, nil
}

func (s CompatSettings) Validate() error {
	if s.SchemaVersion != SchemaVersion {
		return fmt.Errorf("openai-compat settings schema version %d is not supported (want %d)", s.SchemaVersion, SchemaVersion)
	}
	if err := boundedText(s.BaseURL, "base_url", 2048); err != nil {
		return err
	}
	u, err := url.Parse(s.BaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("base_url must be an absolute http or https URL without userinfo, query or fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return fmt.Errorf("base_url: plain http is only allowed for a loopback host")
		}
	default:
		return fmt.Errorf("base_url must be an absolute http or https URL")
	}
	if strings.HasSuffix(s.BaseURL, "/") {
		return fmt.Errorf("base_url must be stored without a trailing slash")
	}
	if err := boundedDisplayText(s.DisplayName, "display_name", maxLabelBytes); err != nil {
		return err
	}
	if !compatdialect.ValidKind(s.HostKind) {
		return fmt.Errorf("host_kind %q is not registered", s.HostKind)
	}
	if !compatdialect.ValidPriceSource(s.PriceSource) {
		return fmt.Errorf("price_source %q must be listing, operator, published or unpriced", s.PriceSource)
	}
	if s.PriceSource == compatdialect.PricePublished && compatdialect.PublishedPriceVendor(s.HostKind) == "" {
		return fmt.Errorf("price_source published needs a host kind with a published price page")
	}
	if (s.PriceSource == compatdialect.PriceOperator) != (s.OperatorPrice != nil || len(s.ModelPrices) > 0) {
		return fmt.Errorf("operator_price or model_prices is required exactly when price_source is operator")
	}
	if len(s.ModelPrices) > MaxCompatModelPrices {
		return fmt.Errorf("model_prices holds at most %d models", MaxCompatModelPrices)
	}
	prices := make([]OperatorPrice, 0, 1+len(s.ModelPrices))
	if s.OperatorPrice != nil {
		prices = append(prices, *s.OperatorPrice)
	}
	for model, price := range s.ModelPrices {
		if err := ValidCompatPriceModel(model); err != nil {
			return err
		}
		prices = append(prices, price)
	}
	for _, p := range prices {
		if !decimalString(p.InputPerMillion) || !decimalString(p.OutputPerMillion) {
			return fmt.Errorf("operator prices must be non-negative decimal strings")
		}
	}
	return s.Dialect.Validate()
}

// MaxCompatModelPrices bounds one account's per-model price table.
const MaxCompatModelPrices = 256

// ValidCompatPriceModel checks a model id used as a price-table key: 1 to 256
// bytes of printable ASCII without spaces, and never "*", which is the
// account-wide row (OperatorPrice).
func ValidCompatPriceModel(model string) error {
	if model == "" || len(model) > 256 || model == "*" {
		return fmt.Errorf("model_prices key must be a model id of 1 to 256 bytes, not \"*\"")
	}
	for _, r := range model {
		if r <= ' ' || r > '~' {
			return fmt.Errorf("model_prices key must be printable ASCII without spaces")
		}
	}
	return nil
}

func loopbackHost(h string) bool {
	return strings.EqualFold(h, "localhost") || h == "127.0.0.1" || h == "::1"
}

func decimalString(v string) bool {
	if v == "" || len(v) > 24 {
		return false
	}
	dot := false
	for i, r := range v {
		switch {
		case r >= '0' && r <= '9':
		case r == '.' && !dot && i > 0 && i < len(v)-1:
			dot = true
		default:
			return false
		}
	}
	return true
}

func validateCompatSettings(raw json.RawMessage) error {
	_, err := DecodeCompatSettings(raw)
	return err
}
