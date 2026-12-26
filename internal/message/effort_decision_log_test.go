package message

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/routing"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// "dynamic" and an effort Auto judged leave the level to Gormlin: never a WARN.
// A level a person set that the model does not have warns once, with the place
// to change it, and later requests keep the line at INFO.
func TestUnsentEffortWarnsOnceAndOnlyForAHandSetLevel(t *testing.T) {
	yes := true
	route := &seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{Effort: &seam.ModelEffortCapability{
		Supported: &yes, Default: "high",
		Levels: map[string]seam.ModelCapabilitySupport{"low": {Supported: &yes}, "high": {Supported: &yes}},
	}}}
	accept := func(configured, source string) string {
		var out bytes.Buffer
		log := slog.New(slog.NewTextHandler(&out, nil))
		for range 2 {
			settings := &seam.ModelRequestSettings{ConfiguredEffort: configured, ConfiguredEffortSource: source}
			resolveConfiguredEffort(settings, route.Capabilities.Effort)
			logAcceptedModelSettings(log, &opState{conversationID: "chat-" + seam.OpaqueID(t.Name()),
				routeModel: route, requestSettings: settings, binding: seam.BindingCoordinate{VendorModelID: "claude-test"}})
		}
		return out.String()
	}
	for _, setting := range [][2]string{{"dynamic", "chat"}, {"dynamic", "admin"}, {"xhigh", "auto"}} {
		got := accept(setting[0], setting[1])
		if strings.Contains(got, "level=WARN") || strings.Count(got, "configured_effort_unsent_reason="+reasonEffortLeftToGormlin) != 2 {
			t.Fatalf("%v must stay on the INFO receipt:\n%s", setting, got)
		}
	}
	got := accept("xhigh", "chat")
	if strings.Count(got, "level=WARN") != 1 || strings.Count(got, "message: configured effort not sent as configured") != 2 ||
		!strings.Contains(got, "Effort chip of this chat") {
		t.Fatalf("a hand-set level must warn once and say where to change it:\n%s", got)
	}
}

// The setting that warned is the pool member's own: another pool with the same
// level warns too, and so does a level that was changed and set again. The
// place to change it is in the cause, which Diagnostics shows.
func TestUnsentPoolEffortWarnsPerPoolAndAgainAfterAChange(t *testing.T) {
	yes := true
	route := &seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{Effort: &seam.ModelEffortCapability{
		Supported: &yes, Default: "high",
		Levels: map[string]seam.ModelCapabilitySupport{"low": {Supported: &yes}, "high": {Supported: &yes}},
	}}}
	accept := func(pool, configured, source string) string {
		var out bytes.Buffer
		settings := &seam.ModelRequestSettings{ConfiguredEffort: configured, ConfiguredEffortSource: source}
		resolveConfiguredEffort(settings, route.Capabilities.Effort)
		logAcceptedModelSettings(slog.New(slog.NewTextHandler(&out, nil)), &opState{conversationID: "chat-" + seam.OpaqueID(t.Name()),
			pooled:     &poolPick{pool: routing.Pool{ID: t.Name() + pool, Name: pool}},
			routeModel: route, requestSettings: settings, binding: seam.BindingCoordinate{VendorModelID: "claude-test"}})
		return out.String()
	}
	for i, step := range []struct {
		pool, configured, source string
		warns                    bool
	}{
		{"Alpha", "xhigh", "pool", true},
		{"Beta", "xhigh", "pool", true}, // another pool's own setting
		{"Alpha", "xhigh", "pool", false},
		{"Alpha", "high", "pool", false}, // changed to a level the model has
		{"Alpha", "xhigh", "pool", true}, // and set again
		{"Alpha", "xhigh", "chat", true}, // a chat level comes before the pool's
		{"Alpha", "xhigh", "pool", false},
		{"Alpha", "xhigh", "chat", true}, // the chat level was cleared and set again
	} {
		got := accept(step.pool, step.configured, step.source)
		if strings.Contains(got, "level=WARN") != step.warns {
			t.Fatalf("step %d %+v:\n%s", i+1, step, got)
		}
		if step.warns && step.source == "pool" && !strings.Contains(got, "change it in Admin > Route pools > "+step.pool+", the Effort of member 1\" effect=") {
			t.Fatalf("step %d: the cause must name the place:\n%s", i+1, got)
		}
	}
}
