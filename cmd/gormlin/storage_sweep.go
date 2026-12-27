package main

import (
	"context"
	"time"

	"github.com/jeffpierce/gormlin/internal/runartifacts"
	"github.com/jeffpierce/gormlin/internal/storagesweep"
)

// installStorageSweeper composes the cleanup service and hands it to the Admin > Storage route
// (bridge.Deps.StorageSweeper), so "Run now" and the sizes reach the same sweeper the hourly pass uses.
// The sweep archives finished command jobs whose result was never detached (its rule, storagesweep archiveRule,
// refuses any job with a waiter transfer or a result delivery), finished child, DAG and goal jobs nothing uses any
// more (storageWork asks the goals, the unfinished runs and the conversation store), and idle conversations; and
// it deletes what was archived longer than the person's delete settings (0 = never). A person's manual archive is
// the path that can meet an owed result; the job lifecycle asks the command job store (RefuseArchive) on that path.
func (c *normalComposition) installStorageSweeper() {
	w, d := c.w, c.d
	sweeper, err := storagesweep.New(storagesweep.Config{
		Context: w.ctx, Jobs: d.homes.Jobs, Files: d.homes.Files, Lifecycle: w.jobFiles,
		Transcripts: w.store, Work: storageWork{files: d.homes.Jobs, store: w.store},
		Settings: d.configAuthority, Log: w.log, Pause: 2 * time.Millisecond, Evidence: runEvidencePruner(c.normal.runArtifacts),
	})
	if err != nil {
		w.log.Warn("storage sweep not installed", "module", "storage", "cause", err.Error(), "effect", "Admin > Storage reports that cleanup is not running; nothing is archived or deleted")
		return
	}
	c.normal.deps.StorageSweeper = sweeper
}

// runEvidencePruner hands the sweep the run evidence store's prune of superseded transcript copies (gormlin_bugs:260).
func runEvidencePruner(store *runartifacts.Store) storagesweep.EvidencePruner {
	if store == nil {
		return nil
	}
	return func(ctx context.Context, minAge, pause time.Duration) (storagesweep.EvidenceReport, error) {
		r, err := store.PruneTranscriptSnapshots(ctx, minAge, pause)
		return storagesweep.EvidenceReport{FilesConsidered: r.FilesConsidered, FilesRemoved: r.FilesRemoved, ObjectsRemoved: r.ObjectsRemoved, ViewsDeduped: r.ViewsDeduped,
			KeptNewest: r.KeptNewest, KeptReferenced: r.KeptReferenced, KeptRecent: r.KeptRecent, KeptUnreadable: r.KeptUnreadable, KeptUnknownRun: r.KeptUnknownRun, KeptBusy: r.KeptBusy,
			Failed: r.Failed, BytesConsidered: r.BytesConsidered, BytesFreed: r.BytesFreed}, err
	}
}

// startStorageSweep runs the scheduled passes (the first a few minutes after start, then hourly) on the
// window's own workers, after the chat has painted. A pass never runs on a request.
func (w *windowStartup) startStorageSweep(c *normalComposition) {
	sweeper, ok := c.normal.deps.StorageSweeper.(*storagesweep.Sweeper)
	if !ok {
		return
	}
	w.workers.Add(1)
	go func() {
		defer w.workers.Done()
		sweeper.Run(w.ctx)
	}()
}
