package dagcontrol

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

type progressProbeStreak struct {
	first    time.Time
	failures int
	warned   bool
}

type progressProbeError struct {
	stage     string
	operation seam.OpaqueID
	err       error
}

// probeRunProgress treats a failed observation as unknown, not proof of a
// wedge. Count consecutive failed observations per run, even if the stage
// or cause changes. No separate map or retry loop is needed.
func (s *Service) probeRunProgress(run seam.DAGRunSummary, streak *progressProbeStreak) bool {
	progress, failure := s.hasProgressSource(run)
	if failure != nil && s.ctx.Err() != nil && (errors.Is(failure.err, context.Canceled) || errors.Is(failure.err, context.DeadlineExceeded)) {
		return true // the service closed, not a new failed observation
	}
	streak.report(s.cfg.Logger, run.RunID, time.Now(), failure)
	return progress || failure != nil
}

func (streak *progressProbeStreak) report(log *slog.Logger, run seam.OpaqueID, now time.Time, failure *progressProbeError) {
	if failure == nil {
		if streak.failures > 0 {
			log.Info("DAG progress probe recovered", "run_id", run, "recovered", true,
				"failed_probes", streak.failures, "outage_ms", now.Sub(streak.first).Milliseconds())
			*streak = progressProbeStreak{}
		}
		return
	}
	if streak.failures == 0 {
		streak.first = now
	}
	streak.failures++
	elapsed := now.Sub(streak.first)
	attrs := []any{"run_id", run, "probe_stage", failure.stage, "consecutive_attempts", streak.failures,
		"outage_ms", elapsed.Milliseconds(), causeAttr(failure.err),
		"effect", "run progress is unknown; the wedge check will retry"}
	if failure.operation != "" {
		attrs = append(attrs, "operation_id", failure.operation)
	}
	level := slog.LevelInfo
	if !streak.warned && (streak.failures >= 3 || elapsed >= 30*time.Second) {
		streak.warned = true
		level = slog.LevelWarn
	}
	log.Log(context.Background(), level, "DAG progress probe failed", attrs...)
}

// hasProgressSource distinguishes a stuck reconciliation pass from a run
// that still has work or a ruling which can move it forward. A readable run
// summary is enough for the common running case; the detail is only read past
// the wedge bound and only where the summary cannot distinguish kinds of wait.
func (s *Service) hasProgressSource(run seam.DAGRunSummary) (bool, *progressProbeError) {
	if finishedRun(run.State) {
		return true, nil
	}
	if s.cfg.Store == nil || run.Progress == nil {
		return run.State == seam.DAGStateHeld || (!run.StopRequested && run.Progress != nil && run.Progress.Active > 0), nil
	}
	if len(s.cfg.Store.PublishedRetryKeys(run.RunID)) > 0 {
		return true, nil
	}
	if run.Progress.Active == 0 && run.Progress.Held == 0 && run.Progress.Pending == 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, runPassBudget)
	defer cancel()
	detail, err := s.cfg.Store.QueryProgress(ctx, run.RunID)
	if err != nil {
		// This probe is not proof of a wedge either way. Report the failed
		// observation, not an unsupported claim about the run.
		return false, &progressProbeError{stage: "query_run", err: err}
	}
	if detail.Run == nil || finishedRun(detail.Run.State) {
		return true, nil
	}
	if !detail.Run.StopRequested && len(detail.Holds) > 0 {
		return true, nil // a current worker ruling or its delivery can advance it
	}
	for _, task := range detail.Run.Tasks {
		if !detail.Run.StopRequested && (task.ReviewHold != nil || task.Reason == "operator_wait" || task.GatedBy != "" ||
			strings.HasPrefix(task.Reason, "waiting_to_retry:")) {
			return true, nil
		}
		for _, attempt := range task.Attempts {
			if attempt.AttemptID != task.CurrentAttemptID || (attempt.State != seam.DAGStatePending && attempt.State != seam.DAGStateRunning) {
				continue
			}
			if attempt.OperationID == "" {
				// A newly admitted worker can still start. A stale pending
				// record by itself is not evidence of an upcoming admission.
				if !detail.Run.StopRequested && attempt.WorkOriginID != "" && !attempt.CreatedAt.IsZero() && time.Since(attempt.CreatedAt) < wedgedAfter {
					return true, nil
				}
				continue
			}
			if s.cfg.Conversations.HasActiveDispatch(attempt.OperationID) {
				return true, nil
			}
		}
	}
	return false, nil
}
