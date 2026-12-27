package openai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// dispatchObs is the per-dispatch observation state. Every method is safe on a
// nil receiver so direct parser callers (tests) need no logger. It records
// counts, lengths, ids, types and booleans only; never message text, summary
// text, tool arguments, headers, credentials or raw bodies.
type dispatchObs struct {
	log      *slog.Logger
	started  time.Time
	endpoint string
	events   map[string]int
	handled  map[string]bool
	sink     *countingSink
	// status and incompleteReason are the terminal response object's bounded
	// codes, kept for a failed turn's usage receipt (responses_usage.go).
	status, incompleteReason string
	// invalidUsage marks a terminal usage object that could not be read.
	invalidUsage   bool
	chatUsageFinal bool
	// providerStopped is the stop reason when OpenAI ended the reply on
	// purpose (refusal, content_filter, ...); "" otherwise.
	providerStopped string
	// images follows this dispatch's hosted image calls; its counts join the
	// usage facts (responses_images.go).
	images *responsesImages
	// sessionHeaders: the request carried session-id and thread-id
	// (subscription_prompt_cache.go).
	sessionHeaders bool
}

type obsKey struct{}

func withObs(ctx context.Context, o *dispatchObs) context.Context {
	return context.WithValue(ctx, obsKey{}, o)
}

func obsFrom(ctx context.Context) *dispatchObs {
	o, _ := ctx.Value(obsKey{}).(*dispatchObs)
	return o
}

func (a *Adapter) newObs(ctx context.Context, req seam.DispatchRequest, endpoint string) *dispatchObs {
	var observationID seam.OpaqueID
	if req.RouteModel != nil {
		observationID = req.RouteModel.ObservationID
	}
	log := a.log.With("operation_id", req.Command.OperationID, "trace_id", req.Command.TraceID,
		"account_id", a.binding.AccountID, "route_instance_id", a.binding.RouteInstanceID,
		"route_generation", a.binding.RouteGeneration, "vendor_model_id", a.binding.VendorModelID,
		"model_observation_id", observationID, "config_revision", req.Command.ConfigRevision,
		"endpoint", endpoint)
	return &dispatchObs{log: log, started: time.Now(),
		endpoint: endpoint, events: map[string]int{}, handled: map[string]bool{}}
}

func (o *dispatchObs) elapsedMS() int64 { return time.Since(o.started).Milliseconds() }

func (o *dispatchObs) begin(ctx context.Context, req seam.DispatchRequest, body []byte, toolCount int) {
	if o == nil {
		return
	}
	var wire struct {
		ReasoningEffort     string            `json:"reasoning_effort"`
		Reasoning           map[string]string `json:"reasoning"`
		MaxCompletionTokens int               `json:"max_completion_tokens"`
		MaxOutputTokens     int               `json:"max_output_tokens"`
	}
	_ = json.Unmarshal(body, &wire)
	effort := wire.ReasoningEffort
	if effort == "" {
		effort = wire.Reasoning["effort"]
	}
	decision, reason := "preserved", "accepted_request_effort"
	wireOutputCap := wire.MaxCompletionTokens
	if wireOutputCap == 0 {
		wireOutputCap = wire.MaxOutputTokens
	}
	decisionName, cause := "dispatch_provider_request", "accepted_request_setting"
	if req.Purpose == "context_compaction" {
		decision, reason = "lowest_supported", "lowest_advertised_effort_for_context_summary"
		decisionName, cause = "dispatch_context_summary", "lowest_advertised_reasoning_effort_on_wire"
		if req.ContextSummaryRetry {
			reason = "lowest_supported_effort_retry_no_explicit_off_control"
			decisionName, cause = "retry_context_summary", "lowest_supported_reasoning_effort_on_wire"
		}
	}
	o.log.InfoContext(ctx, "openai request dispatch", "module", "provider.openai", "receipt", true,
		"decision", decisionName, "cause", cause, "stream", req.Command.Stream,
		"purpose", req.Purpose, "requested_output_cap", req.MaxTokens, "wire_output_cap", wireOutputCap, "wire_effort", effort,
		"effort_decision", decision, "effort_reason", reason, "tool_count", toolCount, "body_bytes", len(body))
}

func (o *dispatchObs) received(ctx context.Context, resp *http.Response, requestID string) {
	if o == nil {
		return
	}
	o.log.InfoContext(ctx, "openai response received", "method", http.MethodPost, "status", resp.StatusCode,
		"request_id", requestID, "elapsed_ms", o.elapsedMS())
}

// warn logs the cause at the point it fires and returns err unchanged.
// A cancelled context is someone stopping this turn or worker on purpose, not a
// fault, so that case logs the same line at Info with effect "stopped as asked"
// and stops reading as a problem in Diagnostics. Every other cause stays Warn.
func (o *dispatchObs) warn(err error) error {
	if o == nil || err == nil {
		return err
	}
	stopped := errors.Is(err, context.Canceled)
	effect := "turn failed"
	if stopped {
		effect = "stopped as asked"
	}
	attrs := []any{"cause", err.Error(), "events_seen", o.totalEvents(),
		"elapsed_ms", o.elapsedMS(), "effect", effect}
	if stopped {
		o.log.Info("openai dispatch error", attrs...)
	} else {
		o.log.Warn("openai dispatch error", attrs...)
	}
	return err
}

func (o *dispatchObs) totalEvents() int {
	n := 0
	for _, c := range o.events {
		n += c
	}
	return n
}

func (o *dispatchObs) ended(ctx context.Context, out seam.DispatchOutcome, err error) {
	if o == nil {
		return
	}
	attrs := []any{"receipt", true, "terminal", out.TerminalEventType, "stop_reason", out.StopReason,
		"tool_calls", len(out.ToolCalls), "failed", err != nil, "elapsed_ms", o.elapsedMS(), "session_headers_sent", o.sessionHeaders}
	if err != nil {
		attrs = append(attrs, "error_type", errorTypeName(err), "error_cause", err.Error())
	}
	if out.Usage != nil {
		attrs = append(attrs, "usage_source", out.Usage.Source)
		var facts map[string]any
		if json.Unmarshal(out.Usage.Facts, &facts) == nil {
			for _, key := range []string{"prompt_tokens", "completion_tokens", "total_tokens", "reasoning_tokens", "cached_tokens", "cache_write_tokens"} {
				if v, ok := facts[key]; ok {
					attrs = append(attrs, key, v)
				}
			}
		}
	} else {
		attrs = append(attrs, "usage_present", false)
	}
	o.log.InfoContext(ctx, "openai dispatch ended", attrs...)
}
