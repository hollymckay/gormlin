package message

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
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
	if got := accept("xhigh", "agent"); !strings.Contains(got, "change it in Admin > Agents, the agent's Effort under Runtime overrides\" effect=") {
		t.Fatalf("the agent's level must name the field on its page:\n%s", got)
	}
}

// defaultLevelLogFile is the log file as Gormlin writes it with no Level set.
// read closes it and returns its lines that hold msg.
func defaultLevelLogFile(t *testing.T) (log *slog.Logger, read func(msg string) []string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "diag.jsonl")
	sink, err := diag.NewFileSink(path, diag.DefaultLogFileMaxBytes, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	return slog.New(diag.New(sink)).With("module", "message"), func(msg string) (lines []string) {
		if err := sink.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, msg) {
				lines = append(lines, line)
			}
		}
		return lines
	}
}

// At the default level the log file keeps the first line about an effort left
// to Gormlin, one per setting and level, and none of its repeats. A model whose
// facts arrive only at dispatch gets its line there.
func TestEffortLeftToGormlinReachesTheLogFileOnce(t *testing.T) {
	yes := true
	route := &seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{Effort: &seam.ModelEffortCapability{
		Supported: &yes, Default: "high", Levels: map[string]seam.ModelCapabilitySupport{"high": {Supported: &yes}},
	}}}
	log, read := defaultLevelLogFile(t)
	for range 3 {
		for _, setting := range [][2]string{{"dynamic", "admin"}, {"xhigh", "auto"}, {"medium", "auto"}} {
			settings := &seam.ModelRequestSettings{ConfiguredEffort: setting[0], ConfiguredEffortSource: setting[1]}
			resolveConfiguredEffort(settings, route.Capabilities.Effort)
			logAcceptedModelSettings(log, &opState{conversationID: "chat-" + seam.OpaqueID(t.Name()),
				routeModel: route, requestSettings: settings, binding: seam.BindingCoordinate{VendorModelID: t.Name()}})
		}
	}
	no := false
	late := seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{Effort: &seam.ModelEffortCapability{Supported: &no}}}
	a := &Authority{readRouteModelChoice: func(context.Context, seam.ConfigRevision, seam.RouteModelIntent) (seam.RouteModelCoordinate, seam.UsageBindingMetadata, *seam.TypedError) {
		return late, seam.UsageBindingMetadata{}, nil
	}}
	for range 2 {
		op := &opState{conversationID: "chat-" + seam.OpaqueID(t.Name()), routeModel: &seam.RouteModelCoordinate{},
			requestSettings: &seam.ModelRequestSettings{ConfiguredEffort: "dynamic", ConfiguredEffortSource: "admin"},
			binding:         seam.BindingCoordinate{VendorModelID: t.Name() + "-late"}}
		logAcceptedModelSettings(log, op)
		a.resolveEffortFromLateObservation(context.Background(), &dispatchJob{op: op, routeModel: op.routeModel, binding: op.binding}, log)
	}
	lines := read("message: configured effort not sent as configured")
	if len(lines) != 4 || !strings.Contains(lines[3], `"decision_point":"provider_request"`) {
		t.Fatalf("want one line per setting and level, the last from dispatch, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		if !strings.Contains(line, `"level":"INFO"`) || !strings.Contains(line, `"durable":true`) || !strings.Contains(line, reasonEffortLeftToGormlin) {
			t.Fatalf("want a durable INFO line: %s", line)
		}
	}
}

// The setting that warned is the pool member's own: another pool with the same
// level warns too, and so does a level that was changed and set again. The
// place to change it is in the cause, which Diagnostics shows. A level Auto
// judged is first once per pool and member too.
func TestUnsentPoolEffortWarnsPerPoolAndAgainAfterAChange(t *testing.T) {
	yes := true
	route := &seam.RouteModelCoordinate{Capabilities: &seam.ModelCapabilities{Effort: &seam.ModelEffortCapability{
		Supported: &yes, Default: "high",
		Levels: map[string]seam.ModelCapabilitySupport{"low": {Supported: &yes}, "high": {Supported: &yes}},
	}}}
	accept := func(pool string, member int, configured, source string) string {
		var out bytes.Buffer
		settings := &seam.ModelRequestSettings{ConfiguredEffort: configured, ConfiguredEffortSource: source}
		resolveConfiguredEffort(settings, route.Capabilities.Effort)
		logAcceptedModelSettings(slog.New(slog.NewTextHandler(&out, nil)), &opState{conversationID: "chat-" + seam.OpaqueID(t.Name()),
			pooled:     &poolPick{pool: routing.Pool{ID: t.Name() + pool, Name: pool}, member: member},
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
		got := accept(step.pool, 0, step.configured, step.source)
		if strings.Contains(got, "level=WARN") != step.warns {
			t.Fatalf("step %d %+v:\n%s", i+1, step, got)
		}
		if step.warns && step.source == "pool" && !strings.Contains(got, "change it in Admin > Integrations > Route pools > "+step.pool+", the Effort of member 1\" effect=") {
			t.Fatalf("step %d: the cause must name the place:\n%s", i+1, got)
		}
	}
	for i, step := range []struct {
		pool   string
		member int
		first  bool
	}{{"Alpha", 0, true}, {"Beta", 0, true}, {"Beta", 1, true}, {"Alpha", 0, false}, {"Beta", 0, false}} {
		if got := accept(step.pool, step.member, "xhigh", routing.EffortAuto); strings.Contains(got, "durable=true") != step.first {
			t.Fatalf("judged step %d %+v:\n%s", i+1, step, got)
		}
	}
}
