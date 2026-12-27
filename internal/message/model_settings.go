package message

import (
	"log/slog"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func logAcceptedModelSettings(log *slog.Logger, op *opState) {
	log.Info("message: permission tier captured", "receipt", true, "decision_point", "acceptance",
		"operation_id", op.operationID, "conversation_id", op.conversationID,
		"tier", op.permissionTier.Tier, "tier_source", op.permissionTier.Source,
		"config_revision", op.permissionTier.ConfigRevision)
	settings := op.requestSettings
	if settings == nil {
		return
	}
	var observation seam.OpaqueID
	capabilities := false
	if op.routeModel != nil {
		observation = op.routeModel.ObservationID
		capabilities = op.routeModel.Capabilities != nil
	}
	basis, basisModel := effortBasisOf(op.routeModel)
	forgetChangedEfforts(op)
	unsentReason, warnUnsent := unsentEffortDecision(op)
	log.Info("message: model request settings captured", "receipt", true,
		"decision_point", "acceptance", "config_revision", op.configRevision,
		"account_id", op.binding.AccountID, "route_instance_id", op.binding.RouteInstanceID,
		"vendor_model_id", op.binding.VendorModelID, "observation_id", observation,
		"capabilities_available", capabilities, "advertised_effort_levels", advertisedLevelCount(op.routeModel),
		"effort_basis", basis, "effort_basis_model", basisModel, "configured_effort", settings.ConfiguredEffort,
		"configured_effort_source", settings.ConfiguredEffortSource, "configured_effort_unsent_reason", unsentReason,
		"requested_effort", settings.RequestedEffort,
		"native_effort", settings.Effort, "effort_mode", settings.EffortMode, "effort_source", settings.EffortSource,
		"max_tokens", settings.MaxTokens, "agent_thinking_configured", settings.Thinking != "",
		"thinking_disposition", settings.ThinkingDisposition, "thinking_reason", settings.ThinkingReason,
		"context_window_hint_configured", settings.ContextWindowTokens != nil,
		"full_input_window", settings.FullInputWindow, "image_generation", settings.ImageGeneration)
	// With the model's levels known, an effort left to Gormlin has its line too.
	// Without them the request may still carry it (dispatch_effort_observation.go).
	if warnUnsent || (unsentReason == reasonEffortLeftToGormlin && !effortFactsUnknown(op.routeModel)) {
		warnUnsentConfiguredEffort(log, op, unsentReason)
	}
}

// advertisedEffortFor returns the model's effort menu for the concrete-effort
// rule, or nil for Ollama routes whose thinking control its adapter resolves
// from the route model itself (that path keeps the legacy resolution).
func advertisedEffortFor(binding seam.BindingCoordinate, route *seam.RouteModelCoordinate) *seam.AdvertisedEffort {
	if strings.HasPrefix(string(binding.RouteTypeID), "RT-OLLAMA-") {
		return nil
	}
	var effort *seam.ModelEffortCapability
	if route != nil && route.Capabilities != nil {
		effort = route.Capabilities.Effort
	}
	advertised := seam.AdvertisedEffortLevels(effort)
	return &advertised
}

func advertisedLevelCount(route *seam.RouteModelCoordinate) int {
	if route == nil || route.Capabilities == nil {
		return 0
	}
	return len(seam.AdvertisedEffortLevels(route.Capabilities.Effort).Levels)
}

func modelRequestSettingsFailure(err error) seam.TypedError {
	cause := "standing_agent_request_settings_invalid"
	message := "A standing-agent request preference is invalid. Correct its maxTokens, contextWindow, or temperature value in Admin."
	if strings.Contains(err.Error(), "maxTokens") {
		cause = "standing_agent_max_tokens_invalid"
	} else if strings.Contains(err.Error(), "contextWindow") {
		cause = "standing_agent_context_window_invalid"
	} else if strings.Contains(err.Error(), "temperature") {
		cause = "standing_agent_temperature_invalid"
	}
	return seam.TypedError{Code: seam.CodeConfigInvalid, Phase: seam.PhaseValidation,
		Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
		Resumption: seam.ResumptionManual, Presentation: seam.PresentationUserAction,
		Message: message, UnderlyingCause: seam.UnderlyingCause{Source: "message.model_request_settings", Type: cause}}
}

func qualifyThinkingPreference(settings *seam.ModelRequestSettings, binding seam.BindingCoordinate, route *seam.RouteModelCoordinate) {
	if settings == nil || settings.Thinking == "" {
		return
	}
	settings.ThinkingDisposition, settings.ThinkingReason = "not_applied", "unsupported_provider_route"
	anthropic := string(binding.RouteTypeID) == "RT-ANTHROPIC-SUBSCRIPTION-MESSAGES" ||
		string(binding.RouteTypeID) == "RT-ANTHROPIC-API-MESSAGES"
	// The Anthropic codec encodes the legacy agent values too (request_thinking.go):
	// "on" and "max" ask for thinking like "adaptive"; "off" sends the model's
	// own off form, or is not applied where the model always thinks.
	switch {
	case anthropic && settings.Thinking == "off":
		form, reason := seam.AnthropicThinkingOff(binding.VendorModelID, settings.Effort)
		if reason != "" {
			settings.ThinkingReason = reason
			return
		}
		if form == "" {
			form = "omitted"
		}
		settings.ThinkingDisposition, settings.ThinkingReason = "applied", "anthropic_thinking_off_"+form
		return
	case settings.Thinking != "adaptive" && (!anthropic || settings.Thinking != "on" && settings.Thinking != "max"):
		settings.ThinkingReason = "provider_thinking_value_not_encodable"
		return
	case !anthropic:
		settings.ThinkingReason = "unsupported_provider_route"
		return
	}
	if route != nil && route.Capabilities != nil && route.Capabilities.Thinking != nil {
		if supported := route.Capabilities.Thinking.Supported; supported != nil && !*supported {
			settings.ThinkingReason = "route_reported_thinking_unsupported"
			return
		}
		if support, ok := route.Capabilities.Thinking.Types["adaptive"]; ok && support.Supported != nil && !*support.Supported {
			settings.ThinkingReason = "route_reported_adaptive_unsupported"
			if budget, ok := route.Capabilities.Thinking.Types["enabled"]; ok && budget.Supported != nil && *budget.Supported {
				settings.ThinkingDisposition, settings.ThinkingReason = "applied", "anthropic_budget_wire"
			}
			return
		}
	}
	settings.ThinkingDisposition, settings.ThinkingReason = "applied", "anthropic_adaptive_wire"
}

// Restore the accepted plan before every provider invocation, including tool
// redispatch and queued continuation. Adapters receive their own deep copies.
func applyAcceptedModelSettings(req *seam.DispatchRequest, job *dispatchJob) {
	if job.op.requestSettings == nil {
		return
	}
	req.RouteModel = seam.CloneRouteModelCoordinate(job.routeModel)
	req.RequestSettings = seam.CloneModelRequestSettings(job.op.requestSettings)
	req.ReasoningEffort = req.RequestSettings.Effort
	req.MaxTokens = req.RequestSettings.MaxTokens
	req.Temperature = req.RequestSettings.Temperature
}
