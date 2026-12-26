package message

import (
	"bytes"
	"context"

	"log/slog"
	"testing"

	"github.com/jeffpierce/gormlin/internal/diag"
	"github.com/jeffpierce/gormlin/internal/provider"
	"github.com/jeffpierce/gormlin/internal/seam"
)

func runRetryLoopWith(t *testing.T, ctx context.Context, adapter seam.ProviderAdapter, log *slog.Logger, down Sink) {
	t.Helper()
	a := &Authority{requestPacer: newProviderPacer(0), log: log}
	op := &opState{operationID: "op-r3", traceID: "trace-r3", commandID: "cmd-r3", configRevision: seam.ConfigRevisionInt(9)}
	req := seam.DispatchRequest{Binding: seam.BindingCoordinate{AccountID: "acct-synthetic", RouteInstanceID: "route-1",
		RouteGeneration: 1, RouteTypeID: "RT-ANTHROPIC-API-MESSAGES"}, Command: seam.SendCommand{MessageID: "m"}}
	wrapped := newSequencedSink(down, op.configRevision, op, seam.SendCommand{CommandID: op.commandID, MessageID: "m"}, "s")
	_, _ = a.dispatchWithHTTPRetry(ctx, &dispatchJob{op: op}, adapter, req, wrapped, wrapped)
}

// instrumented runs body as an adapter attempt the owner counts and holds.
func instrumented(log *slog.Logger, body func(ctx context.Context, unit *diag.Unit, sink seam.StreamSink) (seam.DispatchOutcome, error)) *fakeAdapter {
	return &fakeAdapter{behavior: func(ctx context.Context, req seam.DispatchRequest, sink seam.StreamSink) (out seam.DispatchOutcome, err error) {
		ctx, unit := diag.StartUnit(ctx, log, diag.UnitSpec{Kind: "provider.fake.attempt", Module: seam.ModuleMessage})
		defer provider.EndAttempt(ctx, unit, req.Binding, &out, &err, nil)
		provider.NoteHTTPAttempt(ctx, unit)
		return body(ctx, unit, sink)
	}}
}

func byKind(t *testing.T, logs *bytes.Buffer, kind string) []map[string]any {
	var out []map[string]any
	for _, rec := range unitRecords(t, logs) {
		if rec["unit_kind"] == kind {
			out = append(out, rec)
		}
	}
	return out
}
