package message

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// dynamicEffort is Gemini's advertised default level (provider/gemini
// request_thinking.go). It names no level: it leaves the choice open.
const dynamicEffort = "dynamic"

const reasonEffortLeftToGormlin = "effort_left_to_gormlin"

// warnedEfforts remembers, per setting, the level last reported and what it was
// reported for, so one setting a person has to change is one warning, not one
// per request, and a changed setting is a new one. A level left to Gormlin is
// kept here too: its first line is the one that reaches the log file.
var (
	warnedEffortsMu sync.Mutex
	warnedEfforts   = map[effortSetting]warnedEffort{}
)

// effortSetting is one place that holds an effort: a source and whose it is.
type effortSetting struct{ source, owner string }

type warnedEffort struct {
	configured string
	seen       map[[2]string]bool // model, reason
}

// effortLeftToGormlin reports a setting where nobody picked a level by hand:
// "dynamic", or the level Auto judged for this one message. Sending a level the
// model has is then the expected result, not a setting that was not honored.
func effortLeftToGormlin(settings *seam.ModelRequestSettings) bool {
	return settings.ConfiguredEffort == dynamicEffort || settings.ConfiguredEffortSource == routing.EffortAuto
}

// effortSettingPlace names where the person changes the effort source holds for
// this request, and whose setting it is.
func effortSettingPlace(op *opState, source string) (place string, setting effortSetting) {
	setting.source = source
	switch source {
	case "chat":
		setting.owner = string(op.conversationID)
		return "the Effort chip of this chat, or the effort of the task that started it", setting
	case "agent":
		setting.owner = string(op.standingAgentID)
		return "Admin > Agents, the agent's Effort under Runtime overrides", setting
	case "pool":
		if op.pooled == nil { // a restored turn does not know its member
			return "Admin > Integrations > Route pools, the member's Effort", setting
		}
		setting.owner = fmt.Sprintf("%s:%d", op.pooled.pool.ID, op.pooled.member)
		return fmt.Sprintf("Admin > Integrations > Route pools > %s, the Effort of member %d", op.pooled.pool.Name, op.pooled.member+1), setting
	case routing.EffortAuto:
		// Judged per message: each level is its own entry, so levels that take
		// turns are not a new line every time. Each pool member has its own.
		setting.owner = op.requestSettings.ConfiguredEffort
		if op.pooled != nil {
			setting.owner = fmt.Sprintf("%s:%d:%s", op.pooled.pool.ID, op.pooled.member, setting.owner)
		}
	}
	return "Admin > General, Default thinking level", setting
}

// forgetChangedEfforts drops what was warned about a setting this request shows
// to be changed: the one in force holds another level, or one that would come
// before it (chat, pool, agent, Admin) holds none. Its next warning is new.
func forgetChangedEfforts(op *opState) {
	inForce, configured := op.requestSettings.ConfiguredEffortSource, op.requestSettings.ConfiguredEffort
	switch inForce {
	case "":
		return // the effort rule did not run (Ollama)
	case routing.EffortAuto:
		inForce, configured = "pool", routing.EffortAuto // a member set to auto
	}
	warnedEffortsMu.Lock()
	defer warnedEffortsMu.Unlock()
	for _, source := range []string{"chat", "pool", "agent", "admin"} {
		_, setting := effortSettingPlace(op, source)
		if source != inForce || warnedEfforts[setting].configured != configured {
			delete(warnedEfforts, setting)
		}
		if source == inForce {
			return
		}
	}
}

// firstEffortWarning reports whether this setting, level, model and reason have
// not been reported since the setting was last changed.
func firstEffortWarning(setting effortSetting, configured, model, reason string) bool {
	warnedEffortsMu.Lock()
	defer warnedEffortsMu.Unlock()
	warned := warnedEfforts[setting]
	if warned.configured != configured {
		warned = warnedEffort{configured: configured, seen: map[[2]string]bool{}}
		warnedEfforts[setting] = warned
	}
	key := [2]string{model, reason}
	first := !warned.seen[key]
	warned.seen[key] = true
	return first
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
// is once per setting and model until the setting changes, and says where to
// change it. A level left to Gormlin is the same line at INFO, whose first one
// is written whatever the log floor. Repeats of both are plain INFO.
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
	place, setting := effortSettingPlace(op, settings.ConfiguredEffortSource)
	effect, warn := "the provider receives a different effort than the one configured; change it in "+place, true
	// Diagnostics shows the cause, not the effect, so the place is in both.
	cause := fmt.Sprintf("effort %q was not sent to %s as set (%s); change it in %s",
		settings.ConfiguredEffort, op.binding.VendorModelID, strings.ReplaceAll(reason, "_", " "), place)
	if effortLeftToGormlin(settings) {
		reason, effect, warn = reasonEffortLeftToGormlin, "none: the setting leaves the level to Gormlin", false
		cause = reason
	}
	repeat := !firstEffortWarning(setting, settings.ConfiguredEffort, op.binding.VendorModelID, reason)
	const msg = "message: configured effort not sent as configured"
	fields := []any{"cause", cause, "effect", effect, "decision_point", decisionPoint,
		"repeat", repeat, "reason", reason, "configured_effort", settings.ConfiguredEffort,
		"configured_effort_source", settings.ConfiguredEffortSource, "native_effort", settings.Effort,
		"effort_source", settings.EffortSource, "offered_levels", levels,
		"thinking_disposition", settings.ThinkingDisposition, "thinking_reason", settings.ThinkingReason,
		"account_id", op.binding.AccountID, "route_instance_id", op.binding.RouteInstanceID,
		"vendor_model_id", op.binding.VendorModelID, "effort_basis", kind, "effort_basis_model", model,
		"config_revision", op.configRevision}
	switch {
	case repeat:
		log.Info(msg, fields...)
	case warn:
		log.Warn(msg, fields...)
	default:
		diag.LogDurable(log, msg, fields...)
	}
}
