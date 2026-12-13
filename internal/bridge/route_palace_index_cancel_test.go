package bridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type palaceIndexCancelRecorder struct {
	seam.PalaceIndexService
	actor chan seam.CancelActor
}

func (r palaceIndexCancelRecorder) ControlIndex(ctx context.Context, _ seam.PalaceIndexControl) (seam.PalaceIndexRun, error) {
	actor, _ := seam.CancelActorFrom(ctx)
	r.actor <- actor
	return seam.PalaceIndexRun{}, nil
}

func TestPalaceIndexStopRouteNamesOperator(t *testing.T) {
	lanes := NewLanes(nil)
	defer func() { _ = lanes.Close(context.Background()) }()
	router := &Router{ch: &fakePageChannel{}, log: slog.New(slog.NewTextHandler(testDiscard{}, nil))}
	recorder := palaceIndexCancelRecorder{actor: make(chan seam.CancelActor, 1)}
	router.handleEnvelope(Envelope{CorrelationID: "palace-stop", Kind: KindCommand, SchemaVersion: SchemaPalaceIndexControl,
		Payload: json.RawMessage(`{"database":"main","run_id":"r","action":"stop","command_id":"stop"}`)},
		Deps{Lanes: lanes, PalaceIndex: recorder})
	select {
	case got := <-recorder.actor:
		if got.Actor != seam.CancelActorOperator || got.Via != "palace.index.control" {
			t.Fatalf("Stop actor = %+v, want operator via palace.index.control", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop route never invoked Palace control")
	}
}

func (palaceIndexCancelRecorder) EstimateIndex(context.Context, seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	return seam.PalaceIndexEstimate{}, nil
}
