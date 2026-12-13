package providerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/provider/compatdialect"
	"github.com/jeffpierce/gormlin/internal/provider/compatinfo"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Bounds on one embedder listing. A listing is an operator action in Admin,
// so each bound only stops a misbehaving host from holding the page.
const (
	embedderListTimeout     = 20 * time.Second
	embedderListBodyLimit   = 16 << 20
	ollamaShowLimit         = 64 // local models inspected with /api/show
	fireworksListPageSize   = 200
	fireworksListPageLimit  = 10 // 2,000 catalog rows
	localOllamaAccountLabel = "Local Ollama"
)

// embedderWindowRefused reports a declared window below the one every Palace
// embedding input fits (seam.MinPalaceEmbeddingContextTokens). Such a model is
// not listed, so it cannot be picked. An undeclared window (0) is listed: the
// operator's context setting, bounded below by the same minimum, or the
// host's own refusal of an input decides it.
func embedderWindowRefused(window int) bool {
	return window > 0 && window < seam.MinPalaceEmbeddingContextTokens
}

// ListPalaceEmbedders lists the embedding models the operator can pick. Each
// source is listed on its own; one that fails is reported in Failures and does
// not hide the others.
func (e *PalaceEmbedder) ListPalaceEmbedders(ctx context.Context) (seam.PalaceEmbeddersReply, error) {
	reply := seam.PalaceEmbeddersReply{SchemaVersion: seam.PalaceEmbeddersSchema, Options: []seam.PalaceEmbedderOption{}, Failures: []seam.PalaceEmbedderSourceFailure{}}
	snapshot, err := e.admin.config.Read(ctx)
	if err != nil {
		return reply, palaceEmbedError("config_unavailable", "Configuration is unavailable.")
	}
	ctx, cancel := context.WithTimeout(ctx, embedderListTimeout)
	defer cancel()
	local, err := e.ollamaEmbedders(ctx, snapshot.Config.MemoryEmbeddingOllamaURL)
	reply.Options = append(reply.Options, local...)
	if err != nil {
		reply.Failures = append(reply.Failures, seam.PalaceEmbedderSourceFailure{AccountLabel: localOllamaAccountLabel, Cause: palaceEmbedCause(err)})
	}
	if snapshot.Config.Providers != nil {
		for _, account := range snapshot.Config.Providers.Desired.Accounts {
			if !account.Enabled {
				continue
			}
			if _, _, err := compatRouteOf(*snapshot.Config.Providers, account.ID); err != nil {
				continue // not an OpenAI-compatible account
			}
			options, err := e.accountEmbedders(ctx, snapshot, account.ID, account.Label)
			reply.Options = append(reply.Options, options...)
			if err != nil {
				reply.Failures = append(reply.Failures, seam.PalaceEmbedderSourceFailure{AccountID: account.ID, AccountLabel: account.Label, Cause: palaceEmbedCause(err)})
			}
		}
	}
	e.admin.log.Info("palace embedders listed", "module", "providerhost", "options", len(reply.Options), "failures", len(reply.Failures))
	return reply, nil
}

// ollamaEmbedders reads GET /api/tags, then POST /api/show for each model, and
// keeps the models whose capabilities include "embedding".
func (e *PalaceEmbedder) ollamaEmbedders(ctx context.Context, base string) ([]seam.PalaceEmbedderOption, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := e.getJSON(ctx, http.MethodGet, base+"/api/tags", nil, nil, &tags); err != nil {
		return nil, err
	}
	var out []seam.PalaceEmbedderOption
	for i, m := range tags.Models {
		if i == ollamaShowLimit {
			break
		}
		var show struct {
			Capabilities []string                   `json:"capabilities"`
			ModelInfo    map[string]json.RawMessage `json:"model_info"`
		}
		body, _ := json.Marshal(map[string]string{"model": m.Name})
		if err := e.getJSON(ctx, http.MethodPost, base+"/api/show", body, nil, &show); err != nil {
			return out, err
		}
		if !containsString(show.Capabilities, "embedding") {
			continue
		}
		window := 0
		for key, raw := range show.ModelInfo {
			if strings.HasSuffix(key, ".context_length") {
				_ = json.Unmarshal(raw, &window)
			}
		}
		if embedderWindowRefused(window) {
			continue
		}
		out = append(out, seam.PalaceEmbedderOption{AccountLabel: localOllamaAccountLabel, Model: m.Name, ContextTokens: window, Verified: true})
	}
	return out, nil
}

// accountEmbedders lists one OpenAI-compatible account. Fireworks states the
// model kind in its native catalog (GET /v1/accounts/fireworks/models), so
// only serverless EMBEDDING_MODEL rows that are not rerankers are listed, as
// verified. Other hosts' /models rows do not state a kind; rows whose id
// contains "embed" are listed as unverified.
func (e *PalaceEmbedder) accountEmbedders(ctx context.Context, snapshot config.Snapshot, accountID, label string) ([]seam.PalaceEmbedderOption, error) {
	_, settings, cred, release, err := e.compatLease(ctx, snapshot, accountID)
	if err != nil {
		return nil, err
	}
	defer release()
	if settings.HostKind == compatdialect.KindFireworks {
		return e.fireworksEmbedders(ctx, settings.BaseURL, cred, accountID, label)
	}
	list, err := compatinfo.ListModels(ctx, e.client, settings, cred)
	if err != nil {
		return nil, palaceEmbedError("embedding_listing_failed", "The account's model list could not be read.")
	}
	var out []seam.PalaceEmbedderOption
	for _, m := range list.Models {
		if strings.Contains(strings.ToLower(m.ID), "embed") {
			out = append(out, seam.PalaceEmbedderOption{AccountID: accountID, AccountLabel: label, Model: m.ID})
		}
	}
	return out, nil
}

func (e *PalaceEmbedder) fireworksEmbedders(ctx context.Context, inferenceBase string, cred seam.HTTPCredentialHandle, accountID, label string) ([]seam.PalaceEmbedderOption, error) {
	root, err := url.Parse(inferenceBase)
	if err != nil || root.Host == "" {
		return nil, palaceEmbedError("embedding_listing_failed", "The account's base URL does not parse.")
	}
	catalog := root.Scheme + "://" + root.Host + "/v1/accounts/fireworks/models"
	var out []seam.PalaceEmbedderOption
	token := ""
	for page := 0; page < fireworksListPageLimit; page++ {
		// The filter is Fireworks' own (observed 2026-12-12: 13 rows, one page);
		// the kind is still checked below, so a host that ignores it lists the same.
		query := url.Values{"pageSize": {strconv.Itoa(fireworksListPageSize)}, "filter": {`kind="EMBEDDING_MODEL"`}}
		if token != "" {
			query.Set("pageToken", token)
		}
		var body struct {
			Models []struct {
				Name               string `json:"name"`
				Kind               string `json:"kind"`
				ContextLength      int    `json:"contextLength"`
				SupportsServerless bool   `json:"supportsServerless"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := e.getJSON(ctx, http.MethodGet, catalog+"?"+query.Encode(), nil, cred, &body); err != nil {
			return out, err
		}
		for _, m := range body.Models {
			if m.Kind == "EMBEDDING_MODEL" && m.SupportsServerless && !strings.Contains(strings.ToLower(m.Name), "rerank") && !embedderWindowRefused(m.ContextLength) {
				out = append(out, seam.PalaceEmbedderOption{AccountID: accountID, AccountLabel: label, Model: m.Name, ContextTokens: m.ContextLength, Verified: true})
			}
		}
		if body.NextPageToken == "" {
			break
		}
		token = body.NextPageToken
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out, nil
}

// getJSON sends one bounded request and decodes a 200 JSON reply.
func (e *PalaceEmbedder) getJSON(ctx context.Context, method, target string, body []byte, cred seam.HTTPCredentialHandle, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return palaceEmbedError("embedding_listing_failed", "The listing request could not be created.")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cred != nil {
		if err := cred.Apply(req); err != nil {
			return palaceEmbedError("embedding_credential_unavailable", "The account's credential could not be applied.")
		}
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return palaceEmbedError("embedding_transport", "The host could not be reached.")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, embedderListBodyLimit+1))
	if err != nil || len(raw) > embedderListBodyLimit {
		return palaceEmbedError("embedding_response_bound", "The listing was unreadable or exceeded its size limit.")
	}
	if resp.StatusCode != http.StatusOK {
		return palaceEmbedError("embedding_http_"+strconv.Itoa(resp.StatusCode), "The host refused the listing.")
	}
	if json.Unmarshal(raw, into) != nil {
		return palaceEmbedError("embedding_invalid_json", "The host returned a malformed listing.")
	}
	return nil
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

var _ seam.PalaceEmbedderLister = (*PalaceEmbedder)(nil)
