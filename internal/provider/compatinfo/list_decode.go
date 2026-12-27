package compatinfo

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/onboardingkey"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// listedModel is the generic OpenAI row plus the richer fields OpenRouter
// documents (https://openrouter.ai/docs/api-reference/models/get-models).
// Every extra is optional; absence means unknown.
//
// Fireworks is deliberately NOT mapped beyond the generic row. Its docs
// (https://docs.fireworks.ai/api-reference/list-models, checked 2026-11-02)
// describe only the native GET /v1/accounts/{account_id}/models, whose fields
// are camelCase (contextLength, supportsTools, supportsImageInput, createTime).
// They do not describe the OpenAI-compatible GET /inference/v1/models row, so
// no Fireworks-specific field is read from it and those facts stay unknown.
type listedModel struct {
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	Created             json.RawMessage `json:"created"`
	ContextLength       json.RawMessage `json:"context_length"`
	SupportedParameters *[]string       `json:"supported_parameters"`
	Architecture        *struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	Pricing *struct {
		Prompt     json.RawMessage `json:"prompt"`
		Completion json.RawMessage `json:"completion"`
	} `json:"pricing"`
	TopProvider *struct {
		MaxCompletionTokens json.RawMessage `json:"max_completion_tokens"`
	} `json:"top_provider"`
}

func statusOf(err error) int {
	var t *onboardingkey.Error
	if errors.As(err, &t) {
		return t.HTTPStatus
	}
	return 0
}

func decodeModels(rows []json.RawMessage, settings providerconfig.CompatSettings, host string) (models []seam.ProviderModel, skipped int, truncated bool) {
	models = make([]seam.ProviderModel, 0, len(rows))
	seen := map[string]bool{}
	for _, rawRow := range rows {
		var row listedModel
		if json.Unmarshal(rawRow, &row) != nil || !validID(row.ID) || seen[row.ID] {
			skipped++
			continue
		}
		if len(models) >= seam.ProviderModelLimit {
			truncated = true
			continue
		}
		seen[row.ID] = true
		models = append(models, buildModel(row, settings, host))
	}
	return models, skipped, truncated
}

func buildModel(row listedModel, settings providerconfig.CompatSettings, host string) seam.ProviderModel {
	m := seam.ProviderModel{ID: row.ID, DisplayName: row.ID, RemoteModel: row.ID, RemoteHost: host}
	if row.Name != "" && safeText(row.Name, 512) {
		m.DisplayName = row.Name
	}
	if secs := positiveInt(row.Created); secs != nil && *secs < 1<<40 {
		t := time.Unix(*secs, 0).UTC()
		m.CreatedAt = &t
	}
	m.InputTokenLimit = positiveInt(row.ContextLength)
	caps := &seam.ModelCapabilities{}
	if row.Architecture != nil && len(row.Architecture.InputModalities) > 0 {
		caps.InputModalities = cleanStrings(row.Architecture.InputModalities)
	}
	if row.SupportedParameters != nil {
		caps.ToolCalling = boolPtr(contains(*row.SupportedParameters, "tools"))
		if contains(*row.SupportedParameters, "reasoning") || contains(*row.SupportedParameters, "include_reasoning") {
			caps.Reasoning = boolPtr(true)
		}
	}
	if row.TopProvider != nil {
		caps.OutputTokenLimit = positiveInt(row.TopProvider.MaxCompletionTokens)
	}
	if caps.ToolCalling != nil || caps.Reasoning != nil || caps.OutputTokenLimit != nil || len(caps.InputModalities) > 0 {
		m.Capabilities = caps
	}
	if providerconfig.CompatListingStatesPrices(settings) && row.Pricing != nil {
		m.ListedPrice = listedPrice(row.Pricing.Prompt, row.Pricing.Completion)
	}
	return m
}

// listedPrice needs both rates stated and convertible; otherwise no price.
func listedPrice(prompt, completion json.RawMessage) *seam.ModelListedPrice {
	in, ok1 := priceText(prompt)
	out, ok2 := priceText(completion)
	if !ok1 || !ok2 {
		return nil
	}
	return &seam.ModelListedPrice{InputPerMillion: in, OutputPerMillion: out}
}

func priceText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var n json.Number
		if json.Unmarshal(raw, &n) != nil {
			return "", false
		}
		s = n.String()
	}
	out, err := DecimalPerMillion(s)
	return out, err == nil
}

func positiveInt(raw json.RawMessage) *int64 {
	if len(raw) == 0 {
		return nil
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return nil
	}
	v, err := n.Int64()
	if err != nil {
		f, ferr := n.Float64()
		if ferr != nil || f < 1 || f > 1e12 {
			return nil
		}
		v = int64(f)
	}
	if v <= 0 || v > 100_000_000_000 {
		return nil
	}
	return &v
}

func boolPtr(v bool) *bool { return &v }

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func cleanStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v != "" && safeText(v, 64) && len(out) < 16 {
			out = append(out, v)
		}
	}
	return out
}

func validID(id string) bool {
	return id != "" && safeText(id, 512) && strings.TrimSpace(id) == id && !strings.Contains(id, "\\")
}

func safeText(v string, limit int) bool {
	return len(v) <= limit && utf8.ValidString(v) && strings.IndexFunc(v, unicode.IsControl) < 0
}
