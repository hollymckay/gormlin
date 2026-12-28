package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/jeffpierce/gormlin/internal/provider/readhttp"
	"github.com/jeffpierce/gormlin/internal/seam"
)

const subscriptionInventoryLimit = 8 << 20

type subscriptionRouteDiscoverer struct {
	client *http.Client
	base   string
}

// NewSubscriptionRouteDiscoverer uses the same call shape as NewRouteDiscoverer.
// Discovery reads only the selected account's SIWC inventory.
func NewSubscriptionRouteDiscoverer(base string, client *http.Client) (seam.ProviderModelDiscoverer, error) {
	u, err := url.Parse(base)
	if client == nil || err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "api.openai.com") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/" && u.Path != "/v1") {
		return nil, errors.New("openai subscription: invalid discovery route")
	}
	return &subscriptionRouteDiscoverer{base: "https://api.openai.com", client: client}, nil
}

func (d *subscriptionRouteDiscoverer) DiscoverModels(ctx context.Context, credential seam.CredentialHandle) (seam.ProviderModelList, error) {
	cred, ok := credential.(seam.HTTPCredentialHandle)
	if !ok || cred == nil || cred.ReferenceID() == "" || cred.Generation() < 1 ||
		cred.AuthClass() != seam.AuthClassSubscriptionOAuth {
		return seam.ProviderModelList{}, errors.New("openai subscription: selected OAuth HTTP credential required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/v1/models", nil)
	if err != nil {
		return seam.ProviderModelList{}, fmt.Errorf("openai subscription: build model request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if err := cred.Apply(req); err != nil {
		return seam.ProviderModelList{}, fmt.Errorf("openai subscription: apply selected credential: %w", err)
	}
	resp, err := readhttp.Do(d.client, req, "openai.subscription.responses")
	if err != nil {
		return seam.ProviderModelList{}, fmt.Errorf("openai subscription: model request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return seam.ProviderModelList{}, errors.New("openai subscription: model credential rejected")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return seam.ProviderModelList{}, fmt.Errorf("openai subscription: model request HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, subscriptionInventoryLimit+1))
	if err != nil {
		return seam.ProviderModelList{}, fmt.Errorf("openai subscription: read model inventory: %w", err)
	}
	if len(raw) > subscriptionInventoryLimit {
		return seam.ProviderModelList{}, errors.New("openai subscription: model inventory too large")
	}
	models, err := decodeSubscriptionModels(raw)
	if err != nil {
		return seam.ProviderModelList{}, err
	}
	return seam.ProviderModelList{Models: models, ProviderRequestID: resp.Header.Get("x-request-id")}, nil
}

type subscriptionModel struct {
	Visibility                string `json:"visibility"`
	Slug                      string `json:"slug"`
	DisplayName               string `json:"display_name"`
	ContextWindow             *int64 `json:"context_window"`
	DefaultReasoningEffort    string `json:"default_reasoning_level"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
}

func decodeSubscriptionModels(raw []byte) ([]seam.ProviderModel, error) {
	var body struct {
		Models []subscriptionModel `json:"models"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, errors.New("openai subscription: invalid model inventory")
	}
	if len(body.Models) > seam.ProviderModelLimit {
		return nil, errors.New("openai subscription: model inventory limit exceeded")
	}
	var shape map[string]json.RawMessage
	if json.Unmarshal(raw, &shape) != nil || shape["models"] == nil || string(shape["models"]) == "null" {
		return nil, errors.New("openai subscription: models array missing")
	}
	out := make([]seam.ProviderModel, 0, len(body.Models))
	seen := make(map[string]bool, len(body.Models))
	for _, item := range body.Models {
		if item.Visibility != "list" {
			continue
		}
		if !validSubscriptionText(item.Slug, 512) || !validSubscriptionText(item.DisplayName, 512) || seen[item.Slug] {
			return nil, errors.New("openai subscription: invalid visible model")
		}
		seen[item.Slug] = true
		model := seam.ProviderModel{ID: item.Slug, DisplayName: item.DisplayName,
			RemoteModel: item.Slug, RemoteHost: "api.openai.com"}
		if item.ContextWindow != nil {
			if *item.ContextWindow < 1 {
				return nil, errors.New("openai subscription: invalid context window")
			}
			model.InputTokenLimit = item.ContextWindow
		}
		if len(item.SupportedReasoningEfforts) > 0 || item.DefaultReasoningEffort != "" {
			effort := &seam.ModelEffortCapability{Levels: make(map[string]seam.ModelCapabilitySupport)}
			for _, option := range item.SupportedReasoningEfforts {
				if !seam.ValidReasoningEffort(option.ReasoningEffort) || option.ReasoningEffort == seam.ProviderDefaultEffort {
					return nil, errors.New("openai subscription: invalid effort option")
				}
				if !subscriptionResponsesEffort(option.ReasoningEffort) {
					continue
				}
				supported := true
				effort.Levels[option.ReasoningEffort] = seam.ModelCapabilitySupport{Supported: &supported}
			}
			if item.DefaultReasoningEffort != "" {
				if !seam.ValidReasoningEffort(item.DefaultReasoningEffort) {
					return nil, errors.New("openai subscription: invalid default effort")
				}
				if subscriptionResponsesEffort(item.DefaultReasoningEffort) {
					effort.Default = item.DefaultReasoningEffort
				}
			}
			model.Capabilities = &seam.ModelCapabilities{Effort: effort}
		}
		out = append(out, model)
	}
	return out, nil
}

// The Codex catalog lists two levels the subscription Responses endpoint is
// known to refuse (gormlin_bugs:750).
func subscriptionResponsesEffort(level string) bool {
	return level != "ultra" && level != "persistent"
}

func validSubscriptionText(s string, limit int) bool {
	return s != "" && len(s) <= limit && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

var _ seam.ProviderModelDiscoverer = (*subscriptionRouteDiscoverer)(nil)
