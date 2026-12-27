package exec

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

// quotaLossReason is the exact loss reason joboutput records when a chunk
// would exceed the job's own output quota. A live capture always also reports
// unobserved_tail, so only this reason says bytes were dropped.
const quotaLossReason = "job_quota"

func hasQuotaLoss(coverage *seam.JobOutputCoverage) bool {
	return coverage != nil && slices.Contains(coverage.LossReasons, quotaLossReason)
}

// noteQuotaLoss says in the result that the job's output hit its quota, however
// the call ended: moved and still running, or already ended. The dropped bytes
// are gone for good. A live move starts reading at zero; a terminal preview
// may instead supply a resume cursor. live is true for a transferred waiter
// whose job is not terminal; the result carries no output preview (it is not
// read), so the caller skips it. For an ended job the preview is still read, and
// this notice stands even when that read fails.
func noteQuotaLoss(ctx context.Context, result *ForegroundResult, target seam.JobTarget, observation seam.JobForegroundResult) (live bool) {
	coverage := observation.Status.Output
	if !hasQuotaLoss(coverage) {
		return false
	}
	live = observation.Waiter.State == seam.JobWaiterTransferred && observation.Status.Job.State != seam.JobTerminal
	result.Truncated = true
	result.OutputLossReasons = append([]string(nil), coverage.LossReasons...)
	result.OutputReadAction = outputRoute{Cursor: 0}.readAction(target)
	notice := fmt.Sprintf("This job reached its output limit (%s). %d bytes of output were dropped and cannot be read.", quotaLossReason, coverage.DroppedBytes)
	decision := "job_quota_notice_with_preview"
	if live {
		result.OutputState, result.OutputTailUnobserved = "lost", true
		decision = "job_quota_bypass_preview"
		notice += " No preview is included. Inspect retained output with the jobs tool from cursor 0 (see output_read_action). If unintended and still running, cancel the job with the jobs tool, action cancel, using this job_id."
	} else {
		notice += " Use output_read_action to inspect retained output and gaps, or start at cursor 0 with the jobs tool to read from the beginning."
	}
	result.Notice = strings.TrimSpace(result.Notice + " " + notice)
	slog.InfoContext(ctx, "exec foreground output quota loss noted", "module", "tools.exec", "operation_id", string(tools.ExecutionContextFrom(ctx).OperationID),
		"job_id", target.JobID, "job_attempt_id", target.JobAttemptID, "waiter_id", observation.Waiter.WaiterID, "decision", decision,
		"job_state", observation.Status.Job.State, "dropped_bytes", coverage.DroppedBytes, "loss_reasons", strings.Join(coverage.LossReasons, ","), "receipt", true)
	return live
}

// keepQuotaLoss restores what a successful preview read may have overwritten:
// known quota loss stays reported as truncated, with its reason and its read
// route, whatever the preview concluded.
func keepQuotaLoss(result *ForegroundResult, coverage *seam.JobOutputCoverage, target seam.JobTarget) {
	if !hasQuotaLoss(coverage) {
		return
	}
	result.Truncated = true
	if !slices.Contains(result.OutputLossReasons, quotaLossReason) {
		result.OutputLossReasons = append([]string(nil), coverage.LossReasons...)
	}
	if result.OutputReadAction == "" {
		result.OutputReadAction = outputRoute{Cursor: 0}.readAction(target)
	}
}
