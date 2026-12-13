package providerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/providerconfig"
	"github.com/jeffpierce/gormlin/internal/providerruntime"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// palaceEmbedResponseLimit bounds one embeddings reply: 64 MiB, the same bound
// Palace puts on a local Ollama batch reply (embeddingBatchResponseLimit).
const palaceEmbedResponseLimit = 64 << 20

// PalaceEmbedder sends Palace's hosted-embedder requests through an
// OpenAI-compatible account (seam.PalaceRemoteEmbedder). Each request is one
// POST {base_url}/embeddings with the route lease credential, and one usage
// attempt in the ledger (purpose palace_embedding) priced from the account's
// typed price table. The credential is applied to the request by the lease
// and never read here.
type PalaceEmbedder struct {
	admin  *AccountAdmin
	client *http.Client
}

// palaceEmbedIdleConns keeps one idle connection per request Palace may have
// in flight to a hosted embedder (palace remoteEmbeddingRequests: 16 for an
// index run's wave plus 2), so a wave reuses its connections instead of
// opening new TLS sessions each time. Fixed, not configurable.
const palaceEmbedIdleConns = 18

// NewPalaceEmbedder builds the sender. One keep-alive client is shared by all
// requests: an index run sends up to 16 batch requests at once.
func NewPalaceEmbedder(authority *config.Authority, resources *Resources, log *slog.Logger) *PalaceEmbedder {
	if log == nil {
		log = slog.Default()
	}
	return &PalaceEmbedder{admin: &AccountAdmin{config: authority, resources: resources, log: log},
		client: &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: palaceEmbedIdleConns, IdleConnTimeout: 90 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func palaceEmbedError(cause, message string) error {
	return seam.TypedError{Code: seam.CodeRouteUnavailable, Phase: seam.PhaseRouting, Retryability: seam.RetryExplicitPolicyOnly,
		Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone, Presentation: seam.PresentationUserAction, Message: message,
		UnderlyingCause: seam.UnderlyingCause{Source: "internal/providerhost", Type: cause, Message: cause}}
}

type openAIEmbedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type openAIEmbedReply struct {
	Model string `json:"model"`
	Data  []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Usage *struct {
		PromptTokens int64 `json:"prompt_tokens"`
		TotalTokens  int64 `json:"total_tokens"`
	} `json:"usage"`
}

// compatRouteOf is the account's one OpenAI-compatible route and its settings.
func compatRouteOf(state config.ProviderState, accountID string) (providerconfig.Route, providerconfig.CompatSettings, error) {
	index := -1
	for i, route := range state.Desired.Routes {
		if route.AccountID == accountID && route.TypeID == providerconfig.RouteTypeOpenAICompatHTTP {
			if index >= 0 {
				return providerconfig.Route{}, providerconfig.CompatSettings{}, palaceEmbedError("embedding_account_ambiguous", "The embedding account has more than one OpenAI-compatible route.")
			}
			index = i
		}
	}
	if index < 0 {
		return providerconfig.Route{}, providerconfig.CompatSettings{}, palaceEmbedError("embedding_account_not_found", "The embedding account is not an OpenAI-compatible account in Providers.")
	}
	route := state.Desired.Routes[index]
	settings, err := providerconfig.DecodeCompatSettings(route.Settings)
	if err != nil {
		return route, settings, palaceEmbedError("embedding_account_settings_invalid", "The embedding account's settings do not decode.")
	}
	return route, settings, nil
}

// compatLease resolves the account's one OpenAI-compatible route and leases
// its credential. release must be called once the request is done.
func (e *PalaceEmbedder) compatLease(ctx context.Context, snapshot config.Snapshot, accountID string) (providerconfig.Route,
	providerconfig.CompatSettings, seam.HTTPCredentialHandle, func(), error) {
	state := *snapshot.Config.Providers
	route, settings, err := compatRouteOf(state, accountID)
	if err != nil {
		return route, settings, nil, nil, err
	}
	resolved, err := resolveAccountRouteSelected(state.Desired, state.RouteGenerations, snapshot.Revision, accountID, route.ID)
	if err != nil {
		return route, settings, nil, nil, palaceEmbedError("embedding_route_unavailable", "The embedding account's route is unavailable.")
	}
	lease, err := e.admin.resources.Runtime.AcquireRoute(ctx,
		providerruntime.ResourceKey{RouteInstanceID: seam.OpaqueID(route.ID), Generation: resolved.RouteGeneration},
		seam.OpaqueID(route.AccountID), seam.OpaqueID(route.TypeID), seam.CredentialReferenceID(resolved.CredentialReferenceID))
	if err != nil || lease == nil {
		return route, settings, nil, nil, palaceEmbedError("embedding_route_unavailable", "The embedding account's route is unavailable.")
	}
	cred, ok := lease.Credential().(seam.HTTPCredentialHandle)
	if !ok {
		lease.Release(context.Background())
		return route, settings, nil, nil, palaceEmbedError("embedding_credential_unavailable", "The embedding account's credential is unavailable.")
	}
	return route, settings, cred, func() { lease.Release(context.Background()) }, nil
}

// EmbedRemote implements seam.PalaceRemoteEmbedder.
func (e *PalaceEmbedder) EmbedRemote(ctx context.Context, request seam.PalaceRemoteEmbedRequest) (seam.PalaceRemoteEmbedReply, error) {
	var out seam.PalaceRemoteEmbedReply
	if len(request.Inputs) == 0 || request.Model == "" {
		return out, palaceEmbedError("invalid_request", "An embedding request needs a model and at least one input.")
	}
	snapshot, err := e.admin.config.Read(ctx)
	if err != nil || snapshot.Config.Providers == nil {
		return out, palaceEmbedError("config_unavailable", "Provider configuration is unavailable.")
	}
	route, settings, cred, release, err := e.compatLease(ctx, snapshot, request.AccountID)
	if err != nil {
		return out, err
	}
	defer release()
	commandID := seam.NewOpaqueID()
	usage, err := e.admin.routeUsage(ctx, snapshot, route, seam.ProviderAccountUpdate{CommandID: commandID, AccountID: request.AccountID, Model: request.Model},
		cred, "palace_embedding")
	if err != nil {
		return out, palaceEmbedError("embedding_usage_unqualified", "The embedding request could not be attributed in the usage ledger.")
	}
	attr := usage.Attribution
	attr.AttemptID, attr.DispatchOrdinal, attr.AdmittedAt = seam.NewOpaqueID(), 1, time.Now().UTC()
	if err := usage.Writer.BeginAttempt(ctx, attr); err != nil {
		// A money or request limit holds the request before it is sent.
		return out, palaceEmbedError("embedding_usage_admission_failed", "The usage ledger did not admit the embedding request: "+err.Error())
	}
	effect, sendErr := false, error(nil)
	defer func() {
		result := seam.UsageAttemptResult{TerminalEvent: seam.StreamMessageCompleted, Outcome: "completed", FinishedAt: time.Now().UTC(), NoEffectQualified: !effect}
		if sendErr != nil {
			result.TerminalEvent, result.Outcome, result.Reason = seam.StreamMessageFailed, "failed", palaceEmbedCause(sendErr)
			if ctx.Err() != nil {
				result.TerminalEvent, result.Outcome = seam.StreamMessageCancelled, "cancelled"
			}
		}
		if ferr := usage.Writer.FinishAttempt(context.WithoutCancel(ctx), attr.AttemptID, result); ferr != nil {
			e.admin.log.Warn("palace embedding usage not finalized", "module", "providerhost", "attempt_id", attr.AttemptID, "error", ferr.Error())
		}
	}()
	body, _ := json.Marshal(openAIEmbedRequest{Model: request.Model, Input: request.Inputs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, settings.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		sendErr = palaceEmbedError("invalid_request", "The embedding request could not be created.")
		return out, sendErr
	}
	req.Header.Set("Content-Type", "application/json")
	if err := cred.Apply(req); err != nil {
		sendErr = palaceEmbedError("embedding_credential_unavailable", "The embedding account's credential could not be applied.")
		return out, sendErr
	}
	now := time.Now().UTC()
	if err := usage.Writer.MarkEffect(ctx, attr.AttemptID, seam.UsageEffect{ObservedDestination: seam.DestinationRemote, ObservedAt: now}); err != nil {
		sendErr = palaceEmbedError("embedding_usage_capture_failed", "The usage ledger did not record the request start.")
		return out, sendErr
	}
	effect = true
	if err := usage.Writer.MarkDispatched(ctx, attr.AttemptID, now); err != nil {
		sendErr = palaceEmbedError("embedding_usage_capture_failed", "The usage ledger did not record the request start.")
		return out, sendErr
	}
	start := time.Now()
	reply, requestID, sendErr := e.send(req)
	if sendErr != nil {
		if ctx.Err() != nil {
			sendErr = ctx.Err()
		}
		e.admin.log.Info("palace embedding request", "module", "providerhost", "account_id", request.AccountID, "model", request.Model,
			"inputs", len(request.Inputs), "attempt_id", attr.AttemptID, "elapsed_ms", time.Since(start).Milliseconds(), "outcome", "failed", "cause", palaceEmbedCause(sendErr))
		return out, sendErr
	}
	out, sendErr = orderedEmbeddings(reply, len(request.Inputs))
	tokens := int64(-1)
	if reply.Usage != nil {
		tokens = reply.Usage.PromptTokens
		// The ledger's request-scoped observation, as every chat adapter
		// sends it. An embedding has no output and no prompt cache, so both
		// are stated as 0: the price is input tokens only.
		input, total, zero := reply.Usage.PromptTokens, reply.Usage.TotalTokens, int64(0)
		output, cacheRead, cacheWrite := zero, zero, zero
		observation := seam.UsageObservation{Source: "openai_embeddings.usage", SourceKey: string(attr.AttemptID), Scope: "request_cumulative",
			Counters:          seam.UsageCounters{InputTokens: &input, OutputTokens: &output, TotalTokens: &total, CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite},
			ProviderRequestID: requestID, ObservedAt: time.Now().UTC(), EvidenceClass: "vendor_asserted", Complete: true, Reason: "complete"}
		if oerr := usage.Writer.Observe(ctx, attr.AttemptID, observation); oerr != nil {
			// The host has answered and charged for these vectors: keeping
			// them costs nothing more, while refusing them makes Palace send
			// (and pay for) the same text again. The attempt stays in the
			// ledger without counters, shown as unpriced, never as $0.
			e.admin.log.Warn("palace embedding tokens not recorded", "module", "providerhost", "receipt", true, "attempt_id", attr.AttemptID,
				"prompt_tokens", tokens, "error", oerr.Error(), "effect", "the request is listed in usage without its tokens; its vectors are kept")
		}
	}
	out.PromptTokens = tokens
	e.admin.log.Info("palace embedding request", "module", "providerhost", "account_id", request.AccountID, "model", request.Model,
		"reply_model", reply.Model, "inputs", len(request.Inputs), "prompt_tokens", tokens, "attempt_id", attr.AttemptID,
		"elapsed_ms", time.Since(start).Milliseconds(), "outcome", map[bool]string{true: "observed", false: "failed"}[sendErr == nil])
	if sendErr != nil {
		return seam.PalaceRemoteEmbedReply{}, sendErr
	}
	return out, nil
}

// send performs the POST and decodes a 200 reply within the size bound.
func (e *PalaceEmbedder) send(req *http.Request) (openAIEmbedReply, string, error) {
	var reply openAIEmbedReply
	resp, err := e.client.Do(req)
	if err != nil {
		return reply, "", palaceEmbedError("embedding_transport", "The embedding host could not be reached.")
	}
	defer resp.Body.Close()
	requestID := resp.Header.Get("x-request-id")
	raw, err := io.ReadAll(io.LimitReader(resp.Body, palaceEmbedResponseLimit+1))
	if err != nil || len(raw) > palaceEmbedResponseLimit {
		return reply, requestID, palaceEmbedError("embedding_response_bound", "The embedding response was unreadable or exceeded its size limit.")
	}
	if resp.StatusCode != http.StatusOK {
		lower := strings.ToLower(string(raw))
		if strings.Contains(lower, "context length") || strings.Contains(lower, "too long") || strings.Contains(lower, "maximum context") ||
			strings.Contains(lower, "too many tokens") {
			return reply, requestID, palaceEmbedError("embedding_input_exceeds_context", "Not indexed by meaning: this text is longer than the embedding model's context. No truncated vector was saved.")
		}
		return reply, requestID, palaceEmbedError(fmt.Sprintf("embedding_http_%d", resp.StatusCode), fmt.Sprintf("The embedding host refused the request (HTTP %d).", resp.StatusCode))
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return reply, requestID, palaceEmbedError("embedding_invalid_json", "The embedding host returned a malformed reply.")
	}
	return reply, requestID, nil
}

// orderedEmbeddings puts the reply's vectors in input order. Every index in
// [0, count) must appear exactly once; anything else is refused whole.
func orderedEmbeddings(reply openAIEmbedReply, count int) (seam.PalaceRemoteEmbedReply, error) {
	out := seam.PalaceRemoteEmbedReply{Model: reply.Model, Embeddings: make([][]float32, count)}
	if len(reply.Data) != count {
		return seam.PalaceRemoteEmbedReply{}, palaceEmbedError("invalid_embedding_result", "The embedding host returned a different number of vectors than inputs.")
	}
	for _, d := range reply.Data {
		if d.Index < 0 || d.Index >= count || out.Embeddings[d.Index] != nil || len(d.Embedding) == 0 {
			return seam.PalaceRemoteEmbedReply{}, palaceEmbedError("invalid_embedding_result", "The embedding host returned vectors with missing or repeated indexes.")
		}
		out.Embeddings[d.Index] = d.Embedding
	}
	return out, nil
}

func palaceEmbedCause(err error) string {
	var typed seam.TypedError
	if errors.As(err, &typed) {
		return typed.UnderlyingCause.Type
	}
	if errors.Is(err, context.Canceled) {
		return "embedding_cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "embedding_timeout"
	}
	return "embedding_failed"
}

var _ seam.PalaceRemoteEmbedder = (*PalaceEmbedder)(nil)
