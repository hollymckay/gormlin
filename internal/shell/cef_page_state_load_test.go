//go:build windows || darwin || linux

package shell

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/bridge"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func browserStateMessage(t *testing.T, correlation string) (string, string) {
	t.Helper()
	kind, payload := bridge.OutboundWire(bridge.KindEvent, bridge.SchemaBrowserState, correlation,
		map[string]any{"tabs": correlation})
	message, err := marshalPageEnvelope(kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return kind, message
}

// The Mac shell at 12:10:48 PT on 2026-11-30 (gormlin_bugs:469): the activation
// replay ran, then a late main-frame load start marked the page inactive, and no
// activation followed - every browser state after it stayed parked. The finished
// load's replay must deliver it.
func TestLateLoadStartAfterActivationIsReplayedWhenThatLoadFinishes(t *testing.T) {
	host := &pageStateHostStub{active: true, closing: make(chan struct{}), closed: make(chan struct{})}
	state := new(cefPageState)
	var receipts []string
	receipt := func(name string, _ ...any) { receipts = append(receipts, name) }

	state.beginActivation() // first document starts loading
	if err := state.flush(host, 1, receipt); err != nil {
		t.Fatalf("activation replay: %v", err)
	}
	state.beginActivation() // the late load start, delivered after the activation
	load := state.loadGeneration()

	kind, message := browserStateMessage(t, "tabs-after-late-start")
	if err := state.post(context.Background(), seam.ModuleBrowser, host, 1, kind, message, receipt); err != nil {
		t.Fatalf("browser state after the late load start: %v", err)
	}
	if len(host.messages) != 0 {
		t.Fatalf("posted %d messages while the page was marked inactive, want the state held", len(host.messages))
	}
	if err := state.flushForLoad(load, host, 1, receipt); err != nil {
		t.Fatalf("replay for the finished load: %v", err)
	}
	if len(host.messages) != 1 || host.messages[0] != message {
		t.Fatalf("after the finished load posted %d messages, want the held browser state once", len(host.messages))
	}

	// The page stays active: the next state goes straight through.
	kind, next := browserStateMessage(t, "tabs-next")
	if err := state.post(context.Background(), seam.ModuleBrowser, host, 1, kind, next, receipt); err != nil {
		t.Fatalf("next browser state: %v", err)
	}
	if len(host.messages) != 2 || host.messages[1] != next {
		t.Fatalf("next state not delivered directly; messages=%d", len(host.messages))
	}
}
