package main

import (
	"log/slog"
	"sync"
	"time"

	"github.com/jeffpierce/gormlin/internal/homes"
)

func (w *windowStartup) startBootBackground() {
	startBootBackgroundLoads(homesJobs(w.d.homes), w.log, &w.workers)
	// Finished children from before results were stored small are cut down in the
	// background, a few minutes after boot and then every half hour.
	if w.store != nil {
		w.store.StartChildSlim(w.ctx)
	}
}

// bootJobsIndex is the one call on the jobs store the background start needs.
type bootJobsIndex interface {
	BuildIndexInBackground(trigger string) <-chan error
}

func homesJobs(l *homes.Homes) bootJobsIndex {
	if l == nil || l.Jobs == nil {
		return nil
	}
	return l.Jobs
}

func startBootBackgroundLoads(jobs bootJobsIndex, log *slog.Logger, workers *sync.WaitGroup) {
	if jobs == nil {
		log.Warn("boot background loads skipped", "module", "cli", "jobs_open", jobs != nil,
			"effect", "the jobs index loads when something first needs it")
		return
	}
	started := time.Now()
	built := jobs.BuildIndexInBackground("boot_background")
	log.Info("boot background loads started", "module", "cli", "elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds(),
		"effect", "the jobs index loads beside the chat; readers wait for it")
	workers.Add(1)
	go func() {
		defer workers.Done()
		err := <-built
		attrs := []any{"module", "cli", "stage", "jobs-index-background", "elapsed_ms", time.Since(started).Milliseconds(),
			"elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds(), "ok", err == nil}
		if err != nil {
			log.Warn("boot background stage failed", append(attrs, "cause", err.Error(), "effect", "listings of all jobs retry the read when they run")...)
			return
		}
		log.Info("boot background stage done", attrs...)
	}()
}
