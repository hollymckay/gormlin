package dagcontrol_test

import (
	"context"
	"sync"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// heldTurns keeps the work executor from starting a next turn until released.
type heldTurns struct {
	mu    sync.Mutex
	inner seam.TaskTurnOwner
	open  bool
	asked bool
}

func (h *heldTurns) JudgeTaskTurn(ctx context.Context, obs seam.ChildResultObservation, facts seam.TaskTurnFacts) (seam.ChildResultObservation, error) {
	return h.inner.JudgeTaskTurn(ctx, obs, facts)
}

func (h *heldTurns) NextTaskTurn(ctx context.Context, origin seam.OpaqueID) (seam.NextTaskTurn, error) {
	h.mu.Lock()
	h.asked = true
	open := h.open
	h.mu.Unlock()
	if !open {
		return seam.NextTaskTurn{Wait: "held_by_test"}, nil
	}
	return h.inner.NextTaskTurn(ctx, origin)
}

func (h *heldTurns) release() {
	h.mu.Lock()
	h.open = true
	h.mu.Unlock()
}

func (h *heldTurns) wasAsked() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked
}
