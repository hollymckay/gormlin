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

func foregroundQuotaLoss(observation seam.JobForegroundResult) bool {
	return hasQuotaLoss(observation.Status.Output) || hasQuotaLoss(observation.ObservedQuota)
}

// Project loss after any terminal preview. The move snapshot, status and
// preview are successive views of the same counters, not additive losses.
// Only the loss survives a failed inspect, not the snapshot's tail or route.
func noteQuotaLoss(ctx context.Context, result *ForegroundResult, target seam.JobTarget, observation seam.JobForegroundResult, latest *seam.JobOutputCoverage) {
	status := observation.Status
	live := status.Job.State != seam.JobTerminal
	unavailable := status.OutputUnavailable || latest == nil || result.OutputState == "unavailable"
	var dropped int64
	for _, coverage := range []*seam.JobOutputCoverage{observation.ObservedQuota, status.Output, latest} {
		if coverage != nil {
			dropped = max(dropped, coverage.DroppedBytes)
		}
	}
	historical := unavailable || !hasQuotaLoss(latest) || latest.DroppedBytes < dropped
	prefix := ""
	if historical {
		prefix = "At least "
	}
	result.Truncated = true
	if latest != nil && result.OutputLossReasons == nil {
		result.OutputLossReasons = slices.Clone(latest.LossReasons)
	}
	if !slices.Contains(result.OutputLossReasons, quotaLossReason) {
		result.OutputLossReasons = append(result.OutputLossReasons, quotaLossReason)
	}
	if result.OutputReadAction == "" {
		result.OutputReadAction = outputRoute{Cursor: 0}.readAction(target)
	}
	notice := fmt.Sprintf("This job reached its output limit (%s). %s%d bytes of output were dropped and cannot be read.", quotaLossReason, prefix, dropped)
	decision := "job_quota_notice_with_preview"
	switch {
	case unavailable:
		decision = "job_quota_output_unavailable"
		result.OutputState, result.OutputTailUnobserved = "unavailable", true
		if result.OutputError == "" {
			result.OutputError = status.OutputError
		}
		result.OutputReadAction = "If output becomes available: " + result.OutputReadAction
		notice += " Output is unavailable. No preview is included. To retry from cursor 0, see output_read_action."
	case live:
		decision = "job_quota_bypass_preview"
		result.OutputState, result.OutputTailUnobserved = "lost", true
		notice += " No preview is included. Inspect retained output with the jobs tool from cursor 0 (see output_read_action)."
	default:
		notice += " Use output_read_action to inspect retained output and gaps, or start at cursor 0 with the jobs tool to read from the beginning."
	}
	if live {
		notice += " If unintended and still running, cancel the job with the jobs tool, action cancel, using this job_id."
	}
	result.Notice = strings.TrimSpace(result.Notice + " " + notice)
	slog.InfoContext(ctx, "exec foreground output quota loss noted", "module", "tools.exec", "operation_id", string(tools.ExecutionContextFrom(ctx).OperationID),
		"job_id", target.JobID, "job_attempt_id", target.JobAttemptID, "waiter_id", observation.Waiter.WaiterID, "decision", decision,
		"job_state", status.Job.State, "dropped_bytes", dropped, "dropped_bytes_lower_bound", historical,
		"output_unavailable", unavailable, "output_error", status.OutputError, "loss_reasons", strings.Join(result.OutputLossReasons, ","), "receipt", true)
}
