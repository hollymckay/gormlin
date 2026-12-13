package conversation

import (
	"context"
	"testing"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func TestColdWorkReplayUsesOriginalAcceptance(t *testing.T) {
	s, producer, dispatch, send, accepted := workStopFixture(t)
	if _, err := dispatch.BeginWorkDispatch(context.Background(), send, accepted); err != nil {
		t.Fatal(err)
	}
	// Remove only the process-local books to model reopening the retained
	// transcript; no provider effect or live external account is involved.
	work.mu.Lock()
	delete(work.invocations, dispatch.command.WorkOriginID)
	delete(work.plans, dispatch.command.WorkOriginID)
	delete(work.planCommands, dispatch.command.CommandID)
	work.mu.Unlock()
	journal.mu.Lock()
	delete(journal.intents, string(accepted.OperationID))
	journal.mu.Unlock()
	reopened, err := s.NewWorkDispatch(producer, seam.SurfaceEndpoint{EndpointID: "new-endpoint"}, dispatch.command)
	if err != nil {
		t.Fatal(err)
	}
	_, replay, err := reopened.Prepare(context.Background())
	if err != nil || replay == nil || replay.OperationID != accepted.OperationID || replay.ReceiptID != accepted.ReceiptID {
		t.Fatalf("cold exact acceptance was not retained: %+v %v", replay, err)
	}
}
