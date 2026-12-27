package exec

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	jobtools "github.com/jeffpierce/gormlin/internal/tools/jobs"
)

// ForegroundResult is the bounded model-facing projection. The full admission,
// waiter, output parts and coverage remain available from retained Jobs; this
// result never repeats their binding metadata or base64 output bytes.
type ForegroundResult struct {
	JobID        seam.OpaqueID       `json:"job_id"`
	JobAttemptID seam.OpaqueID       `json:"job_attempt_id"`
	Status       string              `json:"status"`
	JobState     seam.JobState       `json:"job_state"`
	WaiterState  seam.JobWaiterState `json:"waiter_state"`
	Notice       string              `json:"notice,omitempty"`
	// Condition is root_exited_descendants_running when the command's root
	// process exited (exit_code) while processes it started are still alive in
	// the job; Descendants names them. The job is not terminal.
	Condition            string               `json:"condition,omitempty"`
	Descendants          []seam.JobDescendant `json:"descendants,omitempty"`
	Outcome              *seam.JobOutcome     `json:"outcome"`
	ReasonCode           *string              `json:"reason_code"`
	Error                string               `json:"error,omitempty"`
	Runtime              string               `json:"runtime"`
	CWD                  string               `json:"cwd"`
	Stdout               string               `json:"stdout"`
	Stderr               string               `json:"stderr"`
	ExitCode             *int64               `json:"exit_code"`
	DurationMS           *int64               `json:"duration_ms"`
	Truncated            bool                 `json:"truncated"`
	OutputState          string               `json:"output_state"`
	OutputError          string               `json:"output_error,omitempty"`
	OutputLossSpans      []outputLossSpan     `json:"output_loss_spans,omitempty"`
	OutputLossReasons    []string             `json:"output_loss_reasons,omitempty"`
	OutputTailUnobserved bool                 `json:"output_tail_unobserved"`
	OutputReadAction     string               `json:"output_read_action,omitempty"`
	// OutputNextCursor is the jobs output cursor to read omitted output from;
	// the per-stream cursors say where each stream's omitted part begins.
	OutputNextCursor      *int64                      `json:"output_next_cursor,omitempty"`
	StdoutOmittedCursor   *int64                      `json:"stdout_omitted_cursor,omitempty"`
	StderrOmittedCursor   *int64                      `json:"stderr_omitted_cursor,omitempty"`
	OutputRetentionNotice string                      `json:"output_retention_notice,omitempty"`
	StdoutOriginalResult  *seam.ToolResultArtifactRef `json:"stdout_original_result,omitempty"`
	StderrOriginalResult  *seam.ToolResultArtifactRef `json:"stderr_original_result,omitempty"`
}

type outputLossSpan struct {
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Reason string `json:"reason,omitempty"`
}

func runForeground(ctx context.Context, service seam.CommandJobs, policyService seam.ForegroundCommandJobs, producer seam.JobProducer, parent seam.JobParent, call tools.ToolCall, p Params, prepared Prepared, retainer TextResultRetainer) (tools.ToolResult, error) {
	admitted := false
	defer func() {
		if !admitted && prepared.Release != nil {
			prepared.Release()
		}
	}()
	if policyService == nil {
		return tools.ToolResult{}, &jobtools.Error{Code: jobtools.CodeUnavailable, Message: "foreground command jobs are unavailable"}
	}
	deadline, timeout, parentDeadline, err := foregroundTiming(ctx, p.TimeoutSeconds)
	if err != nil {
		return tools.ToolResult{}, err
	}
	intent := seam.JobStartIntent{Producer: producer, Command: seam.JobCommand{
		Command: p.Command, Args: append([]string(nil), p.Args...), Runtime: p.Runtime, Workdir: p.Workdir,
		ResolvedRuntime: prepared.Runtime, Executable: prepared.Executable,
		Argv: append([]string(nil), prepared.Argv...),
	}}
	foreground := seam.JobForegroundIntent{Parent: parent, ExecutionDeadline: deadline,
		ExecutionTimeout: timeout, ParentDeadline: parentDeadline}
	spec := prepared.Spec
	spec.Release = prepared.Release
	spec.BeforeLaunch = operatorGrantBeforeLaunch(ctx)
	admission, err := policyService.StartForeground(ctx, ctx, intent, spec, foreground)
	if err != nil {
		return tools.ToolResult{}, err
	}
	// From this point the execution, not the waiter or returning tool, owns it,
	// so a failed wait leaves what the command did unknown.
	admitted = true
	_, actor, _, err := jobtools.Caller(ctx, call)
	if err != nil {
		return tools.ToolResult{}, tools.WithUncertainEffect(err)
	}
	observation, err := policyService.WaitForeground(ctx, actor, admission.Waiter.JobWaiterIdentity)
	if err != nil {
		return tools.ToolResult{}, tools.WithUncertainEffect(err)
	}
	result := compactForeground(admission.Job, observation)
	quotaLive := observation.Status.Output != nil && slices.Contains(observation.Status.Output.LossReasons, "job_quota") && observation.Waiter.State == seam.JobWaiterTransferred && observation.Status.Job.State != seam.JobTerminal
	if quotaLive {
		result.Truncated, result.OutputState, result.OutputTailUnobserved = true, "lost", true
		result.OutputLossReasons, result.OutputReadAction = append([]string(nil), observation.Status.Output.LossReasons...), outputRoute{Cursor: 0}.readAction(admission.Job.JobTarget)
		result.Notice = strings.TrimSpace(result.Notice + " This job reached its output limit and dropped output (job_quota); the result above does not include its output. " + result.OutputReadAction + " If you did not intend to leave it running in the background, cancel it with the jobs tool, action cancel, using this job_id.")
		slog.InfoContext(ctx, "exec foreground live quota output routed", "module", "tools.exec", "operation_id", string(tools.ExecutionContextFrom(ctx).OperationID), "job_id", admission.Job.JobID, "job_attempt_id", admission.Job.JobAttemptID, "waiter_id", observation.Waiter.WaiterID, "decision", "job_quota_bypass_preview", "dropped_bytes", observation.Status.Output.DroppedBytes, "loss_reasons", strings.Join(observation.Status.Output.LossReasons, ","), "receipt", true)
	}
	if !quotaLive && observation.Status.Output != nil && !observation.Status.OutputUnavailable {
		preview, outputErr := readForegroundOutput(ctx, service, actor, admission.Job.JobTarget)
		if outputErr != nil {
			result.OutputState = "unavailable"
			result.OutputError = outputErr.Error()
		} else {
			// The agent's view first, then bound and retain: the spill copy holds
			// the same text the transcript shows.
			stdout, stderr := commandOutput(ctx, preview.Stdout.String(), preview.Stderr.String())
			result.Notice = strings.TrimSpace(result.Notice + " " + signInNotice(ctx, stdout, stderr) + " " + sharedGitNotice(prepared.sharedGit, stdout, stderr))
			route, routed := foregroundOutputRoute(&preview, stdout, stderr)
			if routed {
				target := admission.Job.JobTarget
				result.Stdout = truncateOutputRoute(stdout, route.marker(target, seam.JobStdout))
				result.Stderr = truncateOutputRoute(stderr, route.marker(target, seam.JobStderr))
				cursor := route.Cursor
				result.OutputNextCursor, result.StdoutOmittedCursor, result.StderrOmittedCursor = &cursor, route.StdoutCursor, route.StderrCursor
			} else {
				result.Stdout, result.Stderr = truncateOutput(stdout), truncateOutput(stderr)
			}
			retained := retainOutputStreams(ctx, retainer, stdout, stderr, preview.StdoutLimited, preview.StderrLimited, routed)
			result.StdoutOriginalResult, result.StderrOriginalResult = retained.Stdout, retained.Stderr
			result.OutputRetentionNotice = retained.Notice
			if preview.RedactedBytes > 0 {
				result.OutputRetentionNotice += fmt.Sprintf(" Retained output projection masked %d credential-shaped bytes before paging.", preview.RedactedBytes)
			}
			if preview.RedactionContextIncomplete {
				result.OutputRetentionNotice += " Redaction context is incomplete because output has gaps or an open/unknown tail."
			}
			result.Truncated = preview.Truncated || outputWasTruncated(stdout) || outputWasTruncated(stderr)
			result.OutputLossSpans = preview.LossSpans
			result.OutputLossReasons = append([]string(nil), preview.Page.Coverage.LossReasons...)
			result.OutputTailUnobserved = preview.Page.Coverage.UnobservedTail || !preview.Page.Coverage.Closed || !preview.Page.Coverage.DrainComplete
			stdoutLimited := outputWasTruncated(stdout) || preview.StdoutLimited
			stderrLimited := outputWasTruncated(stderr) || preview.StderrLimited
			jobsOutputAvailable := preview.Truncated || preview.Page.Coverage.DroppedBytes > 0 || len(preview.LossSpans) > 0 || result.OutputTailUnobserved ||
				stdoutLimited && retained.Stdout == nil || stderrLimited && retained.Stderr == nil
			result.OutputState = foregroundOutputState(observation.Status.Job.State, observation.Status.Output, preview)
			if routed {
				// The jobs tool, not the deferred mcp.read_result, is the route:
				// it pages the retained job output itself, from an exact cursor.
				result.OutputReadAction = route.readAction(admission.Job.JobTarget)
			} else if jobsOutputAvailable {
				// Nothing shown was cut; what is unverified is the tail after this read.
				route = outputRoute{Cursor: preview.ReadThrough, Causes: []string{"tail_unverified"}}
				result.OutputReadAction = route.readAction(admission.Job.JobTarget)
				cursor := route.Cursor
				result.OutputNextCursor = &cursor
			}
			if jobsOutputAvailable {
				result.OutputRetentionNotice = strings.TrimSpace(result.OutputRetentionNotice + " Some command output is missing or its tail is not verified; read it as output_read_action says and inspect its gaps and coverage.")
			}
			slog.InfoContext(ctx, "exec foreground output route decided", "module", "tools.exec",
				"operation_id", string(tools.ExecutionContextFrom(ctx).OperationID),
				"job_id", admission.Job.JobID, "job_attempt_id", admission.Job.JobAttemptID,
				"decision", routeDecision(routed, jobsOutputAvailable), "causes", strings.Join(route.Causes, ","),
				"next_cursor", route.Cursor, "output_state", result.OutputState,
				"stdout_bytes", preview.Stdout.Len(), "stderr_bytes", preview.Stderr.Len(), "loss_spans", len(preview.LossSpans), "receipt", true)
			if (stdoutLimited && retained.Stdout == nil || stderrLimited && retained.Stderr == nil) && result.OutputState == "complete" {
				result.OutputState = "truncated"
			}
		}
	}
	encoded, err := tools.JSONResult(result)
	if err != nil {
		return tools.ToolResult{}, err
	}
	encoded.IsError = foregroundObservationIsError(observation)
	encoded.Failure = foregroundFailure(observation)
	return encoded, nil
}

func compactForeground(job seam.JobRecord, observation seam.JobForegroundResult) ForegroundResult {
	runtimeID := job.Command.Runtime
	if runtimeID == "" {
		runtimeID = job.Command.ResolvedRuntime
	}
	status := observation.Status
	result := ForegroundResult{JobID: job.JobID, JobAttemptID: job.JobAttemptID,
		JobState: status.Job.State, WaiterState: observation.Waiter.State,
		Runtime: runtimeID, CWD: job.Command.ResolvedWorkdir, OutputState: "unavailable"}
	result.Notice = backgroundNotice(job, observation.Waiter, status.Job.State)
	if notice := status.RootExited; notice != nil && status.Job.State != seam.JobTerminal {
		result.Condition, result.Descendants = seam.JobRootExitedDescendantsRunning, notice.Descendants
		code := notice.RootExitCode
		result.ExitCode = &code
		result.Notice = rootExitNotice(job, observation.Waiter, *notice) + " " + result.Notice
	}
	if status.Job.State == seam.JobTerminal {
		result.Status = "terminal"
		if status.Job.Outcome != "" {
			outcome := status.Job.Outcome
			result.Outcome = &outcome
		}
		if status.Job.Exit != nil {
			result.ExitCode = status.Job.Exit.RootExitCode
			result.Notice = strings.TrimSpace(result.Notice + " " + status.Job.Exit.Notice)
		}
		duration := max(0, status.Job.UpdatedAt.Sub(job.CreatedAt).Milliseconds())
		result.DurationMS = &duration
	} else {
		result.Status, result.OutputState = "in_progress", "in_progress"
	}
	if status.Job.ReasonCode != "" {
		reason := status.Job.ReasonCode
		result.ReasonCode = &reason
	} else if observation.Waiter.FenceReason != "" {
		reason := observation.Waiter.FenceReason
		result.ReasonCode = &reason
	}
	result.Error = status.Job.Cause
	if result.Error == "" && result.ExitCode != nil && status.Job.Outcome == seam.JobFailed && status.Job.ReasonCode == "root_nonzero_group_empty" {
		// The settlement code is internal bookkeeping; the model and operator get the exit status.
		result.Error = exitStatusCause(*result.ExitCode)
		result.ReasonCode = nil
	}
	if status.OutputUnavailable {
		result.OutputState = "unavailable"
	}
	return result
}

func foregroundOutputState(jobState seam.JobState, coverage *seam.JobOutputCoverage, preview foregroundOutput) string {
	if jobState != seam.JobTerminal {
		return "in_progress"
	}
	if coverage != nil && (coverage.DroppedBytes > 0 || len(preview.LossSpans) > 0) {
		return "lost"
	}
	if coverage == nil || !coverage.Closed || !coverage.DrainComplete || coverage.UnobservedTail {
		return "partial"
	}
	if preview.Truncated {
		return "truncated"
	}
	return "complete"
}

func qualifyProducer(ctx context.Context, sources seam.JobSourceAuthority, call tools.ToolCall) (seam.JobProducer, seam.JobParent, tools.Origin, error) {
	producer, origin, err := jobtools.Producer(ctx, call)
	if err != nil {
		return seam.JobProducer{}, seam.JobParent{}, origin, err
	}
	if producer.UsageAttemptID == "" {
		return seam.JobProducer{}, seam.JobParent{}, origin, &jobtools.Error{Code: jobtools.CodeOriginMissing, Message: "foreground producing usage coordinates are unavailable"}
	}
	if sources == nil {
		return seam.JobProducer{}, seam.JobParent{}, origin, &jobtools.Error{Code: jobtools.CodeUnavailable, Message: "job source authority is unavailable"}
	}
	qualified, parent, err := sources.QualifyJobProducer(ctx, producer)
	return qualified, parent, origin, err
}

func foregroundTiming(ctx context.Context, timeoutSeconds int) (time.Time, time.Duration, time.Time, error) {
	now := time.Now()
	var timeout time.Duration
	if timeoutSeconds < 0 {
		return time.Time{}, 0, time.Time{}, &jobtools.Error{Code: seam.CodeJobInvalid, Message: "execution timeout must be zero or positive"}
	}
	if timeoutSeconds > int((1<<63-1)/int64(time.Second)) {
		return time.Time{}, 0, time.Time{}, &jobtools.Error{Code: seam.CodeJobInvalid, Message: "execution timeout exceeds supported duration"}
	}
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}
	var parentDeadline time.Time
	if value, ok := ctx.Deadline(); ok {
		parentDeadline = value
	}
	var deadline time.Time
	if timeout > 0 {
		deadline = now.Add(timeout)
	}
	if !parentDeadline.IsZero() && (deadline.IsZero() || parentDeadline.Before(deadline)) {
		deadline = parentDeadline
	}
	if !deadline.IsZero() && !deadline.After(now) {
		if err := ctx.Err(); err != nil {
			return time.Time{}, 0, parentDeadline, err
		}
		return time.Time{}, 0, parentDeadline, context.DeadlineExceeded
	}
	return deadline, timeout, parentDeadline, nil
}

func foregroundObservationIsError(observation seam.JobForegroundResult) bool {
	if observation.Waiter.State == seam.JobWaiterTransferred {
		return false
	}
	return observation.Status.Job.State != seam.JobTerminal || observation.Status.Job.Outcome != seam.JobSucceeded
}
