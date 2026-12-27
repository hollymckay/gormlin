package exec

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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

// The move snapshot, status and each preview page observe the same counters.
// Only the loss survives a newer view without it, not the old tail or route.
type foregroundCoverage struct {
	latest  *seam.JobOutputCoverage
	quota   bool
	dropped int64
}

func (c *foregroundCoverage) observe(coverage *seam.JobOutputCoverage) {
	c.latest = coverage
	if coverage != nil {
		c.quota = c.quota || hasQuotaLoss(coverage)
		c.dropped = max(c.dropped, coverage.DroppedBytes)
	}
}

func (c foregroundCoverage) canPreview(status seam.JobStatus) bool {
	return c.latest != nil && !status.OutputUnavailable && (!c.quota || status.Job.State == seam.JobTerminal)
}

func noteQuotaLoss(ctx context.Context, result *ForegroundResult, target seam.JobTarget, observation seam.JobForegroundResult, coverage foregroundCoverage, previewErr error) {
	latest, dropped := coverage.latest, coverage.dropped
	status := observation.Status
	live := status.Job.State != seam.JobTerminal
	unavailable := status.OutputUnavailable || latest == nil || result.OutputState == "unavailable"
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
		result.OutputNextCursor = new(int64)
	}
	outputCause := status.OutputError
	if previewErr != nil {
		outputCause = previewErrorCause(previewErr)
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
		"output_unavailable", unavailable, "preview_failed", previewErr != nil, "output_error", outputCause,
		"loss_reasons", strings.Join(result.OutputLossReasons, ","), "receipt", true)
}

// A preview can fail after Inspect succeeded. Log its cause without copying
// arbitrary error text (including paths or output) into the receipt.
func previewErrorCause(err error) string {
	var jobErr interface{ JobErrorCode() seam.Code }
	var typed seam.TypedError
	var pointer *seam.TypedError
	switch {
	case errors.As(err, &jobErr):
		return string(jobErr.JobErrorCode())
	case errors.As(err, &typed):
		return string(typed.Code)
	case errors.As(err, &pointer) && pointer != nil:
		return string(pointer.Code)
	case errors.Is(err, context.Canceled):
		return "preview_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "preview_timeout"
	case errors.Is(err, fs.ErrNotExist):
		return "preview_file_missing"
	case errors.Is(err, fs.ErrPermission):
		return "preview_permission_denied"
	case errors.Is(err, errPreviewCursor):
		return "preview_cursor_not_advanced"
	}
	for errors.Unwrap(err) != nil {
		err = errors.Unwrap(err)
	}
	if err.Error() == "torn output log line" {
		return "torn_output_log_line"
	}
	return fmt.Sprintf("preview_read_failed:%T", err)
}
