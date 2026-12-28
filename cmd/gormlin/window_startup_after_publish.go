package main

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// startAfterPublish starts everything that was taken off the path to the first
// painted chat. The page has just been told the host is ready (postNormal), so
// these only compete with the chat for disk and CPU after it can paint:
//
//   - the browser's paint gate starts its timeout, and the browser's phase B
//     (restore_tabs, initial_navigation, ready) waits on it (browser_startup_deferred.go);
//   - the jobs index and the full child assignments load (cmd/gormlin/boot_background.go);
//   - the review history loads (cmd/gormlin/review_load.go);
//   - the job-result recovery pass reads the parent transcripts of finished jobs
//     (jobcomposition.go);
//   - the native toast, taskbar badge and Discord alert deliveries prime and start
//     (alerts_start.go);
//   - the Palace index's boot recovery scan, which decodes every Palace file
//     (palace_index_recovery; internal/palace/index_resume_boot.go).
//   - this computer's Ollama, when it is needed and does not run (onboarding_embedding.go);
//   - the storage cleanup's scheduled passes (first one a few minutes in, then hourly;
//     storage_sweep.go).
//   - the archive month mover, which files what earlier versions archived flat into
//     month folders (archive_months.go).
//
// To add more, call w.afterPublishTask(name, fn): it tracks the goroutine with
// the window's workers and logs how long it took, so the next boot's log says
// what ran after the chat and for how long.
//
// The pumps that wait on publishedCh (dagcontrol, workexecution, the goal check-in
// loop, recoverGoalContinuations) are not started here: they still start when
// the whole composition has published. Each goroutine logs its own outcome.
func (w *windowStartup) startAfterPublish(normal *windowNormal, c *normalComposition) {
	if gate := normal.browser.startupState.paint; gate != nil {
		gate.Arm()
	}
	w.log.Info("window after-publish work started", "module", "cli",
		"browser_phase_b_deferred", normal.browser.startupDeferred(),
		"conversation_id", string(w.d.standing.ConversationID),
		"elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds())
	if normal.browser.startupDeferred() {
		w.workers.Add(1)
		go func() { defer w.workers.Done(); normal.browser.runDeferredStartup(w.ctx) }()
	}
	w.startBootBackground() // jobs index + full child assignments (boot_background.go)
	// nil keeps the worktree age policy off (worktree_sweep.go)
	var storageSettings seam.StorageSettingsReader
	if c.d.configAuthority != nil {
		storageSettings = c.d.configAuthority
	}
	startReviewLoad(w.log, normal.review, w.ctx, w.dagStore, storageSettings)
	if c.jobResults != nil {
		w.workers.Add(1)
		go func() {
			defer w.workers.Done()
			recoverCommandJobResults(w.ctx, c.jobResults, w.log)
		}()
	}
	w.afterPublishTask("alert_deliveries", func() { c.toastDelivery.startAfterPublish(w.ctx, w.log) })
	if normal.palaceIndex != nil {
		w.afterPublishTask("palace_index_recovery", normal.palaceIndex.RecoverAtBoot) // settles runs a previous owner left live; logs reconcile_ms/resume_ms/auto_scan_ms
	}
	if normal.localModels != nil && c.d.configAuthority != nil {
		w.afterPublishTask("needed_ollama", func() { w.startNeededOllama(c.d, normal.localModels) })
	}
	w.startStorageSweep(c)      // storage cleanup: first pass a few minutes from now, then hourly (storage_sweep.go)
	w.startArchiveMonthMover(c) // files flat archived jobs and chats into month folders (archive_months.go)
}

// afterPublishTask runs fn on its own goroutine, owned by the window's workers,
// and logs its elapsed time.
func (w *windowStartup) afterPublishTask(name string, fn func()) {
	w.workers.Add(1)
	go func() {
		defer w.workers.Done()
		started := time.Now()
		fn()
		w.log.Info("window after-publish task done", "module", "cli", "task", name,
			"elapsed_ms", time.Since(started).Milliseconds(),
			"elapsed_ms_since_process_start", bootClock.sinceProcessStart().Milliseconds())
	}()
}
