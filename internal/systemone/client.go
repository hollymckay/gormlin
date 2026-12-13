// Package systemone is Gormlin's client for the decision model on the
// operator's local Ollama: its status (/api/version, /api/tags, /api/ps), one
// decision per message (/v1/systemone) and the operator's Download action
// (/api/pull). It calls only the local Ollama and never logs message text.
// It implements routing.Decider; the question it asks is internal/routing
// question.go.
package systemone

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/depwait"
	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// DefaultURL is the operator's local Ollama when no URL is configured.
const DefaultURL = "http://127.0.0.1:11434"

// statusTimeout bounds each status read; they are small local calls.
const statusTimeout = 2 * time.Second

// Config is the client's fixed setup. Digest is the pinned manifest digest
// (routing.DecisionModelDigest unless a test-only launch flag replaced it).
type Config struct {
	// Endpoint captures configuration with errors and revision. URL is the legacy
	// operation-scoped reader (url.go); BaseURL is
	// used when URL is nil or returns "".
	Endpoint     func(context.Context) (Endpoint, error)
	URL          func(context.Context) string
	BaseURL      string
	Digest       string
	DigestSource string
	// Lifetime bounds an operator-started download.
	Lifetime context.Context
	Log      *slog.Logger
}

// Client is the decision model on the local Ollama.
type Client struct {
	endpoint                   func(context.Context) (Endpoint, error)
	bound                      bool
	revision                   uint64
	owner                      *Client
	children                   map[string]*Client
	activePull                 *Client
	url                        func(context.Context) string
	base, digest, digestSource string
	lifetime                   context.Context
	http                       *http.Client
	log                        *slog.Logger
	mu                         sync.Mutex
	pull                       *routing.DeciderPull
	lastCause                  string
	lastSeen                   bool
	lastModel, lastKind        string
	statusModel                string
	proc                       evidence
	// held is the last probed status reads answer from (status_held.go);
	// probing is open while a probe runs; sink tells the page it moved.
	held    *heldStatus
	probing chan struct{}
	sink    seam.StateChangeSink
	pushes  int64
	// progressPush is armed while a download progress push waits (pull_push.go).
	progressPush *time.Timer
	// keepAlive is what this bound child sends on every decision request.
	keepAlive string
}

func New(cfg Config) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultURL
	}
	if cfg.Digest == "" {
		cfg.Digest, cfg.DigestSource = routing.DecisionModelDigest, "build"
	}
	if cfg.Lifetime == nil {
		cfg.Lifetime = context.Background()
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	// The facade never sends HTTP. Only validated endpoint-bound children do.
	return &Client{endpoint: cfg.Endpoint, children: make(map[string]*Client), url: cfg.URL, base: strings.TrimRight(cfg.BaseURL, "/"), digest: cfg.Digest, digestSource: cfg.DigestSource,
		lifetime: cfg.Lifetime,
		log:      cfg.Log.With(seam.LogKeyModule, string(seam.ModuleRouting))}
}

// digestOf is the manifest digest the spec must have: the 4B follows the
// (test-only) launch override of the pin, the 0.8B is always its own pin.
func (c *Client) digestOf(spec routing.DecisionSpec) string {
	if spec.Model == routing.DecisionGPU.Model {
		return c.digest
	}
	return spec.Digest
}

func (c *Client) pinned(base string, spec routing.DecisionSpec) routing.DeciderStatus {
	return routing.DeciderStatus{Model: spec.Model, Digest: c.digestOf(spec), DownloadBytes: spec.Bytes,
		DigestSource: c.digestSource, OllamaURL: c.endpointLabel(), KeepAlive: c.keepAliveValue()}
}

// probe reads Ollama's version and the pinned model's presence now, reading
// /api/tags once. It changes nothing on the operator's machine.
func (c *Client) probe(ctx context.Context) routing.DeciderStatus {
	tags := &tagsOnce{}
	return c.statusFor(ctx, c.selectSpec(ctx, false, tags), tags)
}

// statusFor is the status of the selected decision model; tags is this
// read's one /api/tags answer.
func (c *Client) statusFor(ctx context.Context, sel selection, tags *tagsOnce) routing.DeciderStatus {
	spec := sel.spec
	base := c.baseURL(ctx)
	out := c.pinned(base, spec)
	out.Processor, out.SelectionWhy = sel.kind, sel.why
	out.Pull = c.pullSnapshotFor(spec.Model)
	if sel.err != nil {
		if failure := destinationFailure(sel.err); failure != nil {
			out.Cause, out.Message = failure.Cause, failure.Message
		} else {
			out.Cause, out.Message = routing.DeciderStatusFailed, "Ollama processor status could not be read ("+netCause(sel.err)+")."
		}
		return c.noted(out)
	}
	if !localURL(base) {
		out.Cause, out.Message = routing.DeciderNotLocal, fmt.Sprintf(
			"Auto asks only this machine's Ollama; the configured Ollama URL %s is not this machine. Point it at localhost to use Auto.", base)
		return c.noted(out)
	}
	var version struct {
		Version string `json:"version"`
	}
	if err := c.getJSON(ctx, "/api/version", 1<<12, &version); err != nil {
		if failure := destinationFailure(err); failure != nil {
			out.Cause, out.Message = failure.Cause, failure.Message
			return c.noted(out)
		}
		out.Cause, out.Message = routing.DeciderUnreachable, fmt.Sprintf(
			"Auto decides each message with %s on this machine's Ollama (%s), which could not be reached (%s). Start Ollama to use Auto.",
			spec.Model, c.endpointLabel(), netCause(err))
		return c.noted(out)
	}
	out.OllamaVersion = version.Version
	if !versionAtLeast(version.Version, routing.MinOllamaVersion) {
		out.Cause, out.Message = routing.DeciderTooOld, fmt.Sprintf(
			"This machine runs Ollama %s; %s needs Ollama %s or newer. Update Ollama to use Auto.",
			version.Version, spec.Model, routing.MinOllamaVersion)
		return c.noted(out)
	}
	found, err := tags.digest(ctx, c, spec)
	switch {
	case destinationFailure(err) != nil:
		failure := destinationFailure(err)
		out.Cause, out.Message = failure.Cause, failure.Message
	case err != nil:
		out.Cause, out.Message = routing.DeciderStatusFailed, fmt.Sprintf("Ollama's model list could not be read (%s).", netCause(err))
	case found == "":
		out.Cause, out.CanDownload = routing.DeciderModelAbsent, true
		out.Message = fmt.Sprintf("The decision model %s is not in this machine's Ollama. Download it (%s) to use Auto.",
			spec.Model, sizeText(spec.Bytes))
	case found != c.digestOf(spec):
		out.Cause, out.CanDownload, out.FoundDigest = routing.DeciderDigestOther, true, found
		out.Message = fmt.Sprintf("Ollama's %s is %s, not the pinned %s, so Gormlin does not ask it. Download the pinned model to use Auto.",
			spec.Model, shortDigest(found), shortDigest(c.digestOf(spec)))
	default:
		out.Ready = true
		out.ResidentBytes = c.residency(ctx, spec).Bytes
	}
	return c.noted(out)
}

// noted logs each change of the decider's status once (INFO); the WARN for
// an operator who sends on Auto is written where the send is refused.
func (c *Client) noted(status routing.DeciderStatus) routing.DeciderStatus {
	c.mu.Lock()
	changed := !c.lastSeen || c.lastCause != status.Cause || c.statusModel != status.Model
	c.lastSeen, c.lastCause, c.statusModel = true, status.Cause, status.Model
	c.mu.Unlock()
	if changed {
		c.log.Info("routing: decision model status", "receipt", true, "ready", status.Ready, "cause", status.Cause,
			"decision_model", status.Model, "model_digest", status.Digest, "digest_source", status.DigestSource,
			"found_digest", status.FoundDigest, "ollama_url", status.OllamaURL, "ollama_version", status.OllamaVersion,
			"min_ollama_version", routing.MinOllamaVersion)
	}
	return status
}

// resident is what Ollama's /api/ps lists for the pinned model.
type resident struct {
	Loaded    bool
	Bytes     int64
	VRAMBytes int64
	ExpiresAt string
}

// psModel is one /api/ps entry: a model Ollama has loaded, its total size,
// how much of it is in GPU memory and when it would be unloaded.
type psModel struct {
	Name      string `json:"name"`
	Model     string `json:"model"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	SizeVRAM  int64  `json:"size_vram"`
	ExpiresAt string `json:"expires_at"`
}

// loadedModels is every model Ollama lists as loaded (/api/ps). Which model it
// is does not matter to the processor evidence: any resident model with GPU
// memory shows Ollama uses a GPU.
func (c *Client) loadedModels(ctx context.Context) ([]psModel, error) {
	var ps struct {
		Models []psModel `json:"models"`
	}
	if err := c.getJSON(ctx, "/api/ps", 1<<20, &ps); err != nil {
		return nil, err
	}
	return ps.Models, nil
}

// residencyIn finds the pinned model among the loaded models.
func (c *Client) residencyIn(models []psModel, spec routing.DecisionSpec) resident {
	for _, model := range models {
		if (model.Name == spec.Model || model.Model == spec.Model) && "sha256:"+strings.TrimPrefix(model.Digest, "sha256:") == c.digestOf(spec) {
			return resident{Loaded: true, Bytes: model.Size, VRAMBytes: model.SizeVRAM, ExpiresAt: model.ExpiresAt}
		}
	}
	return resident{}
}

// residency reads whether Ollama lists the pinned model as loaded (/api/ps),
// how much memory it holds and when it would be unloaded.
func (c *Client) residency(ctx context.Context, spec routing.DecisionSpec) resident {
	models, _ := c.loadedModels(ctx)
	return c.residencyIn(models, spec)
}

// loaded reports whether Ollama lists the pinned model as loaded.
func (c *Client) loaded(ctx context.Context, spec routing.DecisionSpec) bool {
	return c.residency(ctx, spec).Loaded
}

func (c *Client) getJSON(ctx context.Context, path string, limit int64, into any) error {
	// The job that waits for this local call names it in its lane receipt.
	started := time.Now()
	defer func() { depwait.Record(ctx, "ollama GET "+path, time.Since(started)) }()
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.requestURL(path), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &localHTTPStatus{code: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(into)
}

var _ routing.Decider = (*Client)(nil)
