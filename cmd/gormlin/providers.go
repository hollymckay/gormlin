package main

// providers.go — the real provider registries window.go stage 2
// installs. Split from window.go for the 300-line house limit, the same way
// hostready.go was split; the Codex transport bridge lives
// in codextransport.go for the same reason. Composition only: the Anthropic
// adapter over its landed request/SSE codecs, the Codex adapter over the
// landed appserver transport, and the two credential resolvers, all keyed by
// model_binding_id.

import (
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/config"
	credanthropic "github.com/jeffpierce/gormlin/internal/credential/anthropic"
	credcodex "github.com/jeffpierce/gormlin/internal/credential/codex"
	"github.com/jeffpierce/gormlin/internal/provider"
	provanthropic "github.com/jeffpierce/gormlin/internal/provider/anthropic"
	provcodex "github.com/jeffpierce/gormlin/internal/provider/codex"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolspalace "github.com/jeffpierce/gormlin/internal/tools/palace"
)

// Route type ids from the embedded route-instance catalog
// (contracts/catalog/provider-route-instance-catalog.v1.json).
const (
	routeTypeAnthropicMessages = "RT-ANTHROPIC-SUBSCRIPTION-MESSAGES"
	routeTypeCodexAppServer    = "RT-OPENAI-SUBSCRIPTION-APPSERVER"
)

// anthropicMaxTokens is the fallback max_tokens for the subscription
// messages route when a legacy snapshot has no General MaxTokens value.
// Seeded snapshots carry the durable Admin value; this constant only keeps
// older direct callers qualified.
const anthropicMaxTokens = 65536

const claudeCodeSystemPrompt = "You are Claude Code, Anthropic's official CLI for Claude."

// buildProviderRegistries composes one adapter and one resolver per catalog
// binding, keyed by model_binding_id exactly as message.Config expects. A
// binding whose route type has no landed adapter is skipped with a warning —
// never a guessed route.
func buildProviderRegistries(cfg config.Config, registry *tools.Registry, log *slog.Logger) (
	map[seam.OpaqueID]seam.ProviderAdapter, map[seam.OpaqueID]seam.CredentialResolver) {

	adapters := make(map[seam.OpaqueID]seam.ProviderAdapter, len(cfg.Bindings))
	resolvers := make(map[seam.OpaqueID]seam.CredentialResolver, len(cfg.Bindings))

	for _, binding := range cfg.Bindings {
		coord := binding.Coordinate
		switch string(coord.RouteTypeID) {
		case routeTypeAnthropicMessages:
			maxTokens := int(cfg.MaxTokens)
			if maxTokens == 0 {
				maxTokens = anthropicMaxTokens
			}
			codec := anthropicRequestCodec{maxTokens: maxTokens, definitions: func() []tools.ToolDefinition {
				return toolspalace.ModelFacingDefinitions(registry.Definitions())
			}, logger: log}
			adapters[coord.ModelBindingID] = provanthropic.NewAdapter(
				coord.ModelBindingID, nil, codec, provanthropic.NewSSECodec(log), log)
			resolvers[coord.ModelBindingID] = credanthropic.New(credanthropic.Config{
				CredentialsPath: cfg.ClaudeCredentialsPath, Logger: log,
			})
		case routeTypeCodexAppServer:
			adapters[coord.ModelBindingID] = provcodex.NewFactory(coord.ModelBindingID,
				func() (provcodex.Transport, error) { return newCodexTransport(log), nil }, log)
			resolvers[coord.ModelBindingID] = credcodex.New(credcodex.Config{
				CodexHome: cfg.CodexHome, Logger: log,
			})
		default:
			log.Warn("window: no adapter for route type", "effect", "route_type_unusable", "cause", "no_adapter_registered", "module", "cli",
				"route_type_id", string(coord.RouteTypeID), "model_binding_id", string(coord.ModelBindingID))
		}
	}
	return adapters, resolvers
}

// anthropicRequestCodec implements provanthropic.RequestCodec over the landed
// request builder (request.go BuildAPIRequest): model from the resolved
// binding, canonical input split into provider turns (TurnsFromCanonical),
// the host tool catalog, and the route-qualifying system block.
type anthropicRequestCodec struct {
	maxTokens   int
	definitions func() []tools.ToolDefinition
	logger      *slog.Logger
}

func (c anthropicRequestCodec) EncodeBody(req seam.DispatchRequest) ([]byte, error) {
	body, _, err := c.EncodeBodyWithAdjustments(req)
	return body, err
}

// EncodeBodyWithAdjustments also returns what the body does not carry as
// accepted (provanthropic.AdjustingRequestCodec), for the receipt.
func (c anthropicRequestCodec) EncodeBodyWithAdjustments(req seam.DispatchRequest) ([]byte, []seam.RequestAdjustment, error) {
	capabilities := (*seam.ModelCapabilities)(nil)
	provenance := seam.RouteModelObservationUnavailable
	observationID := seam.OpaqueID("")
	if req.RouteModel != nil {
		capabilities = req.RouteModel.Capabilities
		provenance = req.RouteModel.ObservationProvenance
		observationID = req.RouteModel.ObservationID
	}
	settings := req.RequestSettings
	requestedEffort, effort, effortMode := req.ReasoningEffort, req.ReasoningEffort, seam.ModelEffortExplicit
	maxTokens, temperature := req.MaxTokens, req.Temperature
	if settings != nil {
		requestedEffort, effort, effortMode = settings.RequestedEffort, settings.Effort, settings.EffortMode
		maxTokens, temperature = settings.MaxTokens, settings.Temperature
	}
	adaptiveDecision := "capabilities_missing"
	if capabilities != nil {
		adaptiveDecision = "thinking_metadata_missing"
		if capabilities.Thinking != nil {
			adaptiveDecision = "adaptive_type_missing"
			if entry, ok := capabilities.Thinking.Types["adaptive"]; ok {
				adaptiveDecision = "adaptive_support_unreported"
				if entry.Supported != nil {
					adaptiveDecision = "reported_unsupported"
					if *entry.Supported {
						adaptiveDecision = "reported_supported"
					}
				}
			}
		}
	}
	if c.logger != nil {
		c.logger.Debug("anthropic request encoding decision", "module", "provider.anthropic",
			"operation_id", string(req.Command.OperationID), "trace_id", string(req.Command.TraceID),
			"command_id", string(req.Command.CommandID), "account_id", string(req.Binding.AccountID),
			"route_instance_id", string(req.Binding.RouteInstanceID), "route_generation", req.Binding.RouteGeneration,
			"model_id", req.Binding.VendorModelID, "observation_id", string(observationID),
			"observation_provenance", provenance,
			"capabilities_available", capabilities != nil, "requested_effort", requestedEffort,
			"native_effort", effort, "effort_mode", effortMode,
			"adaptive_decision", adaptiveDecision)
	}
	historyTurns, projection := provanthropic.ProjectTranscriptHistory(
		provanthropic.TurnsFromTranscript(req.History), req.Binding)
	if projection.Omitted > 0 && c.logger != nil {
		c.logger.Info("anthropic history omitted non-replayable thinking parts", "module", "provider.anthropic", "receipt", true,
			"operation_id", string(req.Command.OperationID), "trace_id", string(req.Command.TraceID),
			"account_id", string(req.Binding.AccountID), "route_instance_id", string(req.Binding.RouteInstanceID),
			"model_id", req.Binding.VendorModelID, "omitted_count", projection.Omitted,
			"unsigned_count", projection.Unsigned, "foreign_target_count", projection.ForeignTarget,
			"invalid_part_count", projection.InvalidPart, "unsupported_format_count", projection.Unsupported,
			"binding_enforced_count", projection.BindingEnforced)
	}
	turns := historyTurns
	if req.WorkingTurns != nil {
		turns = append(turns, provanthropic.TurnsFromWorkingSequence(*req.CurrentPromptWorkingTurns())...)
	} else {
		turns = append(turns, provanthropic.TurnsFromCanonical(req.CurrentPromptInput())...)
	}
	system := provanthropic.SystemInstructionBlocks(anthropicRouteIdentity(req.Binding), req.AgentDefinition)
	if host := provider.HostContextInstructions(req); host != "" {
		system = append(system, provanthropic.SystemBlock{Type: "text", Text: host})
	}
	if req.History.Recovery != nil && req.History.Recovery.Text != "" {
		system = append(system, provanthropic.SystemBlock{Type: "text", Text: req.History.Recovery.Text, Dynamic: true})
	}
	definitions := c.toolDefinitions(req)
	body, report, err := provanthropic.BuildAPIRequestReport(provanthropic.RequestInput{
		Model:           req.Binding.VendorModelID,
		Binding:         req.Binding,
		Capabilities:    capabilities,
		RequestSettings: settings,
		Effort:          effort,
		MaxTokens: func() int {
			if maxTokens > 0 {
				return int(maxTokens)
			}
			return c.maxTokens
		}(),
		Temperature:         temperature,
		Messages:            turns,
		System:              system,
		Tools:               definitions,
		Stream:              req.Command.Stream,
		EnablePromptCache:   true,
		Purpose:             req.Purpose,
		ContextSummaryRetry: req.ContextSummaryRetry,
	})
	if err != nil {
		return nil, nil, err
	}
	logAnthropicRequestDecisions(c.logger, req, report)
	logAnthropicFinalWireContext(c.logger, req, body)
	return body, report.Adjustments(projection), nil
}

// deferrableTool is one provider tool definition; DeferLoading keeps it out of
// the model's context until tool_search loads it (Anthropic defer_loading).
type deferrableTool struct {
	tools.ToolDefinition
	DeferLoading bool `json:"defer_loading,omitempty"`
}

// toolDefinitions uses the accepted host catalog for an ordinary dispatch.
// The live supplier remains only for legacy direct codec callers that lack a
// host snapshot; context preparation never advertises executable tools.
// With deferred loading the whole catalog is sent, always-loaded tools and
// tool_search first, each deferred tool marked defer_loading.
func (c anthropicRequestCodec) toolDefinitions(req seam.DispatchRequest) []deferrableTool {
	if req.Purpose == "context_compaction" {
		return nil
	}
	if req.HostTools == nil {
		if c.definitions == nil {
			return nil
		}
		live := c.definitions()
		out := make([]deferrableTool, 0, len(live))
		for _, d := range live {
			out = append(out, deferrableTool{ToolDefinition: d})
		}
		return out
	}
	advertised, deferred := req.HostTools.Advertised(true)
	definitions := make([]deferrableTool, 0, len(advertised))
	for _, definition := range advertised {
		definitions = append(definitions, deferrableTool{ToolDefinition: tools.ToolDefinition{Name: definition.Name,
			Description: definition.Description, InputSchema: append([]byte(nil), definition.InputSchema...)},
			DeferLoading: deferred[definition.Name]})
	}
	return definitions
}
