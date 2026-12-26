package message

import (
	"context"
	"log/slog"
	"sync"

	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// dynamicEffort is Gemini's advertised default level (provider/gemini
// request_thinking.go). It names no level: it leaves the choice open.
const dynamicEffort = "dynamic"

const reasonEffortLeftToGormlin = "effort_left_to_gormlin"

// warnedEfforts holds each setting and model already warned about, so one
// setting a person has to change is one warning, not one per request.
var warnedEfforts sync.Map

type warnedEffort struct {
	source, configured, model, reason string
	owner                             seam.OpaqueID // the chat or agent that holds the setting
}

// effortLeftToGormlin reports a setting where nobody picked a level by hand:
// "dynamic", or the level Auto judged for this one message. Sending a level the
// model has is then the expected result, not a setting that was not honored.
func effortLeftToGormlin(settings *seam.ModelRequestSettings) bool {
	return settings.ConfiguredEffort == dynamicEffort || settings.ConfiguredEffortSource == routing.EffortAuto
}

// effortSettingPlace names where the person changes the configured effort, and
// whose setting it is.
func effortSettingPlace(op *opState) (place string, owner seam.OpaqueID) {
	switch op.requestSettings.ConfiguredEffortSource {
	case "chat":
		return "the Effort chip of this chat, or the effort of the task that started it", op.conversationID
	case "agent":
		return "Admin > Agents, the agent's Effort", op.standingAgentID
	case "pool":
		return "Admin > Route pools, the member's Effort", ""
	}
	return "Admin > General, Default thinking level", ""
}

// effortBasisOf names where the route model's effort facts came from when
// Gormlin supplied them (OpenAI's catalog), or "provider"/"none".
func effortBasisOf(route *seam.RouteModelCoordinate) (kind, model string) {
	if route == nil || route.Capabilities == nil || route.Capabilities.Effort == nil {
		return "none", ""
	}
	if basis := route.Capabilities.Effort.Basis; basis != nil {
		return basis.Kind, basis.Model
	}
	return "provider", ""
}

// unsentEffortDecision says why a chat/agent/Admin effort is not sent as
// configured ("" when it is) and whether that is a WARN. A substituted level,
// and a missing control the operator chose or Gormlin cannot explain, warn.
// The shared Admin default meeting a model known to take no effort (a chat
// model, an effort-rejecting reasoning model, or a provider-reported
// supported=false) is the expected case, so it stays on the INFO receipt.
// provider_default and an empty setting ask for nothing, and a setting that
// leaves the level to Gormlin is never a WARN.
func unsentEffortDecision(op *opState) (reason string, warn bool) {
	settings := op.requestSettings
	if settings == nil || settings.ConfiguredEffort == "" || settings.ConfiguredEffort == seam.ProviderDefaultEffort ||
		settings.ConfiguredEffort == settings.Effort {
		return "", false
	}
	if effortLeftToGormlin(settings) {
		return reasonEffortLeftToGormlin, false
	}
	if settings.Effort != "" {
		return "level_not_offered_by_model", true
	}
	if effortFactsUnknown(op.routeModel) {
		return "capabilities_not_yet_observed", false
	}
	if settings.ConfiguredEffortSource == "admin" && knownWithoutEffort(op.routeModel) {
		return "admin_default_not_applicable_to_model", false
	}
	return "model_has_no_effort_control", true
}

func effortFactsUnknown(route *seam.RouteModelCoordinate) bool {
	return route == nil || route.Capabilities == nil || route.Capabilities.Effort == nil
}

// knownWithoutEffort reports a model whose facts positively say it takes no
// effort setting, as opposed to one whose effort facts are missing or unknown.
func knownWithoutEffort(route *seam.RouteModelCoordinate) bool {
	if route == nil || route.Capabilities == nil || route.Capabilities.Effort == nil {
		return false
	}
	effort := route.Capabilities.Effort
	if effort.Basis != nil {
		return effort.Basis.Kind == seam.EffortBasisNotReasoning || effort.Basis.Kind == seam.EffortBasisNotAccepted
	}
	return effort.Supported != nil && !*effort.Supported
}

// warnUnsentConfiguredEffort records, at WARN, a configured effort the
// accepted request does not carry as configured: another of the model's
// levels is sent, or nothing is sent where the setting could matter. The WARN
// is once per setting and model and says where to change it; repeats, and a
// level left to Gormlin, are the same line at INFO.
func warnUnsentConfiguredEffort(log *slog.Logger, op *opState, reason string) {
	warnUnsentConfiguredEffortAt(log, op, reason, "acceptance")
}

func warnUnsentConfiguredEffortAt(log *slog.Logger, op *opState, reason, decisionPoint string) {
	settings := op.requestSettings
	var levels []string
	if op.routeModel != nil && op.routeModel.Capabilities != nil {
		levels = seam.AdvertisedEffortLevels(op.routeModel.Capabilities.Effort).Levels
	}
	kind, model := effortBasisOf(op.routeModel)
	place, owner := effortSettingPlace(op)
	effect, warn, repeat := "the provider receives a different effort than the one configured; change it in "+place, true, false
	if effortLeftToGormlin(settings) {
		reason, effect, warn = reasonEffortLeftToGormlin, "none: the setting leaves the level to Gormlin", false
	} else {
		_, repeat = warnedEfforts.LoadOrStore(warnedEffort{source: settings.ConfiguredEffortSource, owner: owner,
			configured: settings.ConfiguredEffort, model: op.binding.VendorModelID, reason: reason}, true)
	}
	log.Log(context.Background(), warnWhen(warn && !repeat), "message: configured effort not sent as configured", "effect", effect, "decision_point", decisionPoint,
		"repeat", repeat, "reason", reason, "configured_effort", settings.ConfiguredEffort,
		"configured_effort_source", settings.ConfiguredEffortSource, "native_effort", settings.Effort,
		"effort_source", settings.EffortSource, "offered_levels", levels,
		"thinking_disposition", settings.ThinkingDisposition, "thinking_reason", settings.ThinkingReason,
		"account_id", op.binding.AccountID, "route_instance_id", op.binding.RouteInstanceID,
		"vendor_model_id", op.binding.VendorModelID, "effort_basis", kind, "effort_basis_model", model,
		"config_revision", op.configRevision)
}
