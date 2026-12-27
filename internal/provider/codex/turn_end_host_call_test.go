package codex

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type noSink struct{}

func (noSink) Emit(seam.StreamEvent) error { return nil }

// gormlin_bugs 428, 234: Codex ended its turn while a task_hold waited, and
// the whole attempt failed. The turn is complete, the waiting call ends, and
// Codex, which no longer waits for it, is offered no result.
func TestATurnCodexEndsDuringAHostCallIsCompleted(t *testing.T) {
	waiting := make(chan struct{})
	control := &seam.HostToolControl{Definitions: []seam.ToolDefinition{{Name: "dag"}},
		Execute: func(ctx context.Context, _ seam.ToolCall) (seam.ToolResult, error) {
			close(waiting)
			<-ctx.Done()
			return seam.ToolResult{}, ctx.Err()
		}}
	a, session := &Adapter{}, &seam.ProviderSession{ProviderSessionID: "thread", ProviderTurnID: "turn"}
	log := slog.New(slog.DiscardHandler)
	host := newHostDispatch(context.Background(), seam.DispatchRequest{HostTools: control}, session, log)
	defer host.close()
	var seq int64
	offered := false
	reply := func(result *hostCallCompletion, _ error) { offered = offered || result != nil }
	if err := host.admit(a, "call", "dag", json.RawMessage(`{"action":"task_hold"}`), nil, reply, noSink{}, &seq, "message", ""); err != nil {
		t.Fatal(err)
	}
	<-waiting
	out, err := a.finishNativeTurn(log, session, noSink{}, &seq, "message", "completed", nil, host, newAssistantReportTracker(), nil, nil)
	if err != nil || out.Failure != nil || out.TerminalEventType != seam.StreamMessageCompleted {
		t.Fatalf("turn ended as %q, failure %v, error %v", out.TerminalEventType, out.Failure, err)
	}
	if offered || host.inFlight != 0 {
		t.Errorf("result offered to Codex: %v, calls still open: %d", offered, host.inFlight)
	}
}
