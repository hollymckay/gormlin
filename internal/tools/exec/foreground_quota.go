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
// are gone for good; only what was kept before the limit can be read, from
// cursor zero. live is true when the waiter was moved and the job is still
// running; the result then carries no output preview at all (the preview is not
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
	notice := fmt.Sprintf("This job reached its output limit (%s) and %d bytes of its output were dropped; they cannot be read. "+
		"Only the output kept before the limit can be read, with the jobs tool from cursor 0 (see output_read_action).", quotaLossReason, coverage.DroppedBytes)
	decision := "job_quota_notice_with_preview"
	if live {
		result.OutputState, result.OutputTailUnobserved = "lost", true
		decision = "job_quota_bypass_preview"
		notice += " The result above does not include its output. If you did not intend to leave the job running in the background, cancel it with the jobs tool, action cancel, using this job_id."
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
