package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/sandbox/container"
	"log/slog"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/conversation"
	"github.com/jeffpierce/gormlin/internal/dag"
	"github.com/jeffpierce/gormlin/internal/homes"
	"github.com/jeffpierce/gormlin/internal/hostprocess"
	"github.com/jeffpierce/gormlin/internal/jobcontrol"
	"github.com/jeffpierce/gormlin/internal/joboutput"
	"github.com/jeffpierce/gormlin/internal/jobprocess"
	"github.com/jeffpierce/gormlin/internal/jobs"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// Recovery reads the jobs home, which boot opens before this runs.
// Recovery runs before any tool admission and never relaunches saved intents.
func buildCommandJobs(ctx context.Context, l *homes.Homes, dataRoot string, log *slog.Logger) (*jobcontrol.Authority, error) {
	owner, err := hostprocess.Current(ctx)
	if err != nil {
		return nil, fmt.Errorf("command jobs: host identity: %w", err)
	}
	objects, err := openImageObjects(dataRoot)
	if err != nil {
		return nil, fmt.Errorf("command jobs: object store: %w", err)
	}
	store := jobs.NewStore(l, log)
	authority, err := jobcontrol.New(jobcontrol.Options{
		Store: store, OutputStore: joboutput.NewStore(l, *objects, store, log),
		Launcher: &container.Launcher{Inner: jobprocess.NewWithOptions(log, jobprocess.Options{GuardLogPath: filepath.Join(dataRoot, "logs", "jobguard.log.jsonl")}), Manager: sharedContainerManager(log)}, Owner: owner, Observe: hostprocess.Observe, KillOrphan: jobprocess.KillOrphan, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	recovery, err := authority.Recover(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("command jobs: recovery: %w", err), closeCommandJobs(authority, log))
	}
	log.Info("command jobs ready", "module", "jobs", "receipt", true,
		"owner_pid", owner.PID, "owner_creation_token", owner.CreationToken,
		"recovery_inspected", recovery.Inspected, "recovery_interrupted", recovery.Interrupted,
		"recovery_held", recovery.Held, "automatic_relaunch", false)
	return authority, nil
}

func closeCommandJobs(authority *jobcontrol.Authority, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), windowCloseTimeout)
	err := authority.Close(ctx)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		log.Warn("command jobs shutdown still draining; keeping homes open", "effect", "shutdown_waits_for_job_writers", "module", "jobs", "receipt", true, "cause", err.Error())
		// The shell is already stopped. Give the owned process callbacks and
		// output writers more time, then end: the next start settles their jobs.
		ctx, cancel = context.WithTimeout(context.Background(), quitBound)
		err = authority.Close(ctx)
		cancel()
		if err != nil {
			noteShutdownIncomplete([]string{"command-jobs"})
		}
	}
	if err != nil {
		log.Error("command jobs shutdown unresolved", "module", "jobs", "receipt", true,
			"cause", err.Error(), "effect", "retained jobs still require cleanup or terminal recovery")
		return err
	}
	log.Info("command jobs shutdown complete", "module", "jobs", "receipt", true)
	return nil
}

// Both authorities share the jobs home.
// The result recovery pass runs once the host is published (recoverCommandJobResults).
func commandJobResults(ctx context.Context, authority *jobcontrol.Authority, conversations *conversation.Store, dagStore *dag.Store) (seam.JobResultOutbox, seam.JobResultPublisher, error) {
	store, ok := authority.Store.(*jobs.Store)
	if !ok {
		return nil, nil, fmt.Errorf("command jobs: result store is unavailable")
	}
	store.SetJobResultResolutionDependencies(jobResultParentStatusReader{conversations: conversations, dag: dagStore}, conversations)
	return store, conversation.NewJobResultPublisher(conversations, store), nil
}

// recoverCommandJobResults runs the bounded recovery pass for results owed from before this start: for up
// to 64 retained terminal jobs whose delivery is not settled (pending, held that can change, or enrolled
// without its saved publication) it queues the result. An enrolled result with its saved publication is
// delivered and is neither read nor queued again. It blocks until the pass ends, so start it with `go` after
// Publish, passing the outbox commandJobResults returned. It logs its own outcome
// (INFO "job result rebuild complete" or WARN "job result rebuild failed"); a failure leaves the
// delivery pump working, since the pump's own recovery pass covers the same ground. When the pass ends it warms the
// archived-job index (Store.WarmArchived) in the same goroutine.
func recoverCommandJobResults(ctx context.Context, outbox seam.JobResultOutbox, log *slog.Logger) {
	store, ok := outbox.(*jobs.Store)
	if !ok {
		log.Warn("job result rebuild failed", "module", "jobs", "cause", "result store is unavailable",
			"effect", "no recovery pass ran; the delivery pump's own recovery pass still runs")
		return
	}
	_, _ = store.RecoverOutbox(ctx) // outcome and cause are logged by RecoverOutbox
	// Then read the archived command jobs the job list and DAG run evidence show, so the first Jobs panel open after
	// boot finds them in memory instead of waiting for the archive (logged as "archived command jobs indexed").
	store.WarmArchived(ctx)
}
