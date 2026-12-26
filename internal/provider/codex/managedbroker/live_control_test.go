package managedbroker

import (
	"context"
	"errors"
	"github.com/jeffpierce/gormlin/internal/seam"
	"testing"
)

// Admission-only construction regression: no process or provider is involved.
// A cancelled/failed durable reservation must not create a native stop effect.
func TestLiveStopReservationFailureLeavesTargetUntouched(t *testing.T) {
	b := ownershipFixture()
	p := participantFixture(t, b, Spec{Kind: "dispatch", OperationID: "op", ThreadID: "thread"})
	p.turn, p.turnIssued = "turn", true
	if err := p.QualifyLiveControl(seam.ProviderSession{ProviderSessionID: "thread", ProviderTurnID: "turn"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	state := p.Snapshot()
	result, err := p.Apply(ctx, seam.ProviderLiveCommand{CommandID: "stop", Expected: state, Action: seam.ProviderLiveStop}, func(context.Context) error {
		// Snapshot reentrancy also verifies BeforeEffect holds no broker lock.
		if p.Snapshot().ParticipantID != state.ParticipantID {
			t.Fatal("participant changed")
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || result.Issued || p.interrupt != nil || p.live.stopRequested || p.closing || p.live.pins != 0 {
		t.Fatal("control caller cancellation mutated target or leaked reservation")
	}
	called := false
	_, err = p.Apply(context.Background(), seam.ProviderLiveCommand{CommandID: "stale", Expected: state, Action: seam.ProviderLiveStop}, func(context.Context) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("stale revision reached effect reservation")
	}
}
