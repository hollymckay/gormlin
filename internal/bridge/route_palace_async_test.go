package bridge

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// The fake provider holds the work at the network boundary. A short lane must
// still deliver independent replies, and closing must cancel held work.
type blockingPalaceSemantic struct{ entered chan string }

func (s *blockingPalaceSemantic) EmbedMemory(ctx context.Context, _ seam.PalaceEmbedRequest) (seam.PalaceEmbedReceipt, error) {
	s.entered <- "embed"
	<-ctx.Done()
	// The Palace adapter may translate context cancellation to a typed error
	// without retaining context.Canceled in its error chain.
	return seam.PalaceEmbedReceipt{}, seam.TypedError{Code: seam.CodeRouteUnavailable, Message: "translated cancellation"}
}

func (s *blockingPalaceSemantic) SearchMemories(ctx context.Context, _ seam.PalaceSemanticQuery) (seam.PalaceSemanticPage, error) {
	s.entered <- "search"
	<-ctx.Done()
	return seam.PalaceSemanticPage{}, ctx.Err()
}

type blockingPalaceIndex struct{ entered chan string }

func (s *blockingPalaceIndex) StartIndex(ctx context.Context, _ seam.PalaceIndexStart) (seam.PalaceIndexRun, error) {
	s.entered <- "start"
	<-ctx.Done()
	return seam.PalaceIndexRun{}, ctx.Err()
}

func (*blockingPalaceIndex) ReadIndex(context.Context, seam.PalaceIndexQuery) (seam.PalaceIndexStatus, error) {
	return seam.PalaceIndexStatus{Database: "main"}, nil
}

func (*blockingPalaceIndex) ControlIndex(context.Context, seam.PalaceIndexControl) (seam.PalaceIndexRun, error) {
	return seam.PalaceIndexRun{RunID: "run"}, nil
}

func TestPalaceProviderWorkLeavesBridgeLanesAvailable(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	lanes := NewLanes(log)
	page := &fakePageChannel{}
	entered := make(chan string, 3)
	deps := Deps{Lanes: lanes, PalaceSemantic: &blockingPalaceSemantic{entered: entered}, PalaceIndex: &blockingPalaceIndex{entered: entered}}
	Attach(page, deps)
	page.invoke(string(KindCommand), rawEnvelope(t, SchemaPalaceSemanticEmbed, "embed", map[string]any{}))
	page.invoke(string(KindQuery), rawEnvelope(t, SchemaPalaceSemanticSearch, "search", map[string]any{}))
	page.invoke(string(KindCommand), rawEnvelope(t, SchemaPalaceIndexStart, "start", map[string]any{}))
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("provider work did not start independently")
		}
	}
	page.invoke(string(KindQuery), rawEnvelope(t, SchemaPalaceIndexStatus, "status", map[string]any{}))
	page.invoke(string(KindCommand), rawEnvelope(t, SchemaPalaceIndexControl, "control", map[string]any{}))
	commandDone, diagnosticDone := make(chan struct{}), make(chan struct{})
	if ok, _ := lanes.Submit(seam.LaneCommand, "other-command", func(context.Context) { close(commandDone) }); !ok {
		t.Fatal("command was not admitted")
	}
	if ok, _ := lanes.Submit(seam.LaneDiagnostic, "other-diagnostic", func(context.Context) { close(diagnosticDone) }); !ok {
		t.Fatal("diagnostic was not admitted")
	}
	for _, done := range []<-chan struct{}{commandDone, diagnosticDone} {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("short lane blocked by provider work")
		}
	}
	want := map[string]bool{"status": false, "control": false}
	deadline := time.After(3 * time.Second)
	for !want["status"] || !want["control"] {
		for _, post := range page.snapshot() {
			if reply, ok := post.payload.(outboundPayload); ok {
				if _, exists := want[reply.CorrelationID]; exists {
					want[reply.CorrelationID] = true
				}
			}
		}
		select {
		case <-deadline:
			t.Fatalf("status/control replies blocked: %v", want)
		case <-time.After(time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := lanes.Close(ctx); err != nil {
		t.Fatalf("closing did not settle blocked provider work: %v", err)
	}
	for _, post := range page.snapshot() {
		if reply, ok := post.payload.(errorPayload); ok && reply.Error.Code == seam.CodeCancelled {
			want[reply.CorrelationID] = true
		}
	}
	for _, corr := range []string{"embed", "search", "start"} {
		if !want[corr] {
			t.Errorf("no correlated cancellation reply for %s", corr)
		}
	}
}

func (*blockingPalaceIndex) EstimateIndex(context.Context, seam.PalaceIndexEstimateQuery) (seam.PalaceIndexEstimate, error) {
	return seam.PalaceIndexEstimate{}, nil
}
