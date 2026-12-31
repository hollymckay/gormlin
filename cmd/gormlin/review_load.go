package main

import (
	"context"
	"log/slog"

	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/review"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// startReviewLoad recovers only review runs with outstanding effects or
// interrupted writes. The executor starts after settlement; history is read
// by its callers. A request can also start the same gated load. Keep the
// worktree passes behind recovery so they see the retained release decisions.
func startReviewLoad(log *slog.Logger, host *review.Host, ctx context.Context, workers *dag.Store, settings seam.StorageSettingsReader) {
	if host == nil {
		return
	}
	log.Info("review load started", "module", "review")
	go func() {
		if err := host.Load(); err != nil {
			return
		}
		if workers != nil {
			runWorktreeSweeps(ctx, log, workers, settings)
		}
	}()
}
