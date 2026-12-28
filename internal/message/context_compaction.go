package message

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jeffpierce/gormlin/internal/contextbudget"
	"github.com/jeffpierce/gormlin/internal/contextplan"
	"github.com/jeffpierce/gormlin/internal/seam"
)

// prepareHostContext is Gormlin's own context preparation: it applies the
// saved summary checkpoint and writes a new one when the conversation needs
// it, when the person asked (/compact), or when a new native thread must start
// from a summary (job.nativeThreadSeed).
func (a *Authority) prepareHostContext(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter,
	req seam.DispatchRequest, budgeted **seam.DispatchContextBudget) (result seam.DispatchRequest, resultErr error) {
	store, supported := a.store.(seam.ContextCheckpointStore)
	if job.nativeThreadSeed && !supported {
		return req, errors.New("the conversation store cannot save the summary a new native thread starts from")
	}
	if !supported || req.Purpose != "" {
		if err := a.ensureHistoryFloor(ctx, job, &req, nil, "request_applies_no_saved_summary"); err != nil {
			return req, err
		}
		prepared, err := contextplan.Project(req, nil)
		if err == nil {
			if req.Purpose == "" {
				job.projectGoalPrompt(&prepared)
			}
			a.logPreparedContext(job, req, prepared, nil, "dispatch")
		}
		return prepared, err
	}
	if recovery := job.contextOverflow; recovery != nil && recovery.prepared != nil {
		return a.reprojectOverflowCheckpoint(ctx, job, req, budgeted, recovery.prepared)
	}
	target := seam.ContextCheckpointTarget{ConversationID: job.cmd.ConversationID,
		HeadID: job.cmd.ConversationHeadID, Generation: job.cmd.ExpectedConversationGeneration,
		OperationID: job.op.operationID}
	if req.WorkingTurns != nil {
		target.WorkingRevision = req.WorkingTurns.Revision
	}
	checkpoint, err := store.LoadContextCheckpoint(ctx, target)
	if err != nil {
		return req, prepStep(prepStepLoadCheckpoint, fmt.Errorf("load prepared conversation context: %w", err))
	}
	if err := a.ensureHistoryFloor(ctx, job, &req, checkpoint, "applied_summary_does_not_cover_floor"); err != nil {
		return req, prepStep(prepStepProjectContext, err)
	}
	projected, compatibility, err := contextplan.ProjectWithCompatibility(req, checkpoint)
	if err != nil {
		return req, prepStep(prepStepProjectContext, err)
	}
	// A store implementation can return an unusable record even though the
	// conversation store normally filters it. Do not advertise skipped coverage.
	if checkpoint != nil && !compatibility.Usable() {
		a.log.Warn("message: context checkpoint passed over", "module", "message",
			"operation_id", target.OperationID, "conversation_id", target.ConversationID,
			"checkpoint_id", checkpoint.ID, "cause", compatibility.Cause,
			"summary_bytes", compatibility.SummaryBytes, "narrative_bytes", compatibility.NarrativeBytes,
			"effect", "full retained provider-view history used")
		checkpoint = nil
	}
	job.projectGoalPrompt(&projected)
	if checkpoint != nil {
		a.log.Debug("message: context checkpoint projected", "module", "message",
			"operation_id", job.op.operationID, "conversation_id", target.ConversationID,
			"checkpoint_id", checkpoint.ID, "covered_generation", checkpoint.CoveredGeneration,
			"covered_working_sequence", checkpoint.CoveredWorkingSequence,
			"accepted_head_id", target.HeadID, "accepted_generation", target.Generation,
			"remaining_history_entries", len(projected.History.Entries))
	}
	measurement := a.contextMeasurement(ctx, job.cmd.ConversationID, req.Binding, req.RouteModel)
	measurement = contextbudget.ApplyContextBudget(measurement, requestContextBudget(job, req))
	// One measurement (observed, estimated, or Gormlin's local estimate when the
	// provider reported nothing usable) and one window from the shared order
	// for the keyframe, the decision, chunk sizing and the fit check.
	measurement, window, observed := a.resolveContextPreparation(ctx, job, req, projected, measurement, checkpoint)
	window = job.contextOverflowWindow(window) // overflow recovery: size below the provider's limit
	policy := contextbudget.FromSettings(&job.op.generalSettings.ContextCompaction)
	budget := policy.ForWindow(window)
	if job.keyframe != nil && !job.keyframe.sent {
		// Before the first user-facing provider request, refresh from the
		// same occupancy snapshot that informs preparation. Once dispatched,
		// the exact rendered frame is immutable for the remaining tool loop.
		if req.RequestSettings != nil {
			measurement.ConfiguredWindowTokens = req.RequestSettings.ContextWindowTokens
		}
		job.setHarnessKeyframe(&projected, formatHarnessKeyframeWithPolicy(time.Now(), req.History, req.Binding,
			job.op.permissionTier.Tier, req.ReasoningEffort, measurement, policy))
		req.Keyframe = projected.Keyframe
		a.logPreparedKeyframeMeasurement(job, measurement, budget)
	}
	if checkpoint != nil {
		appendCompletedContextCheckpoint(job, &projected, *checkpoint)
		req.Keyframe = projected.Keyframe
	}
	toolTokens, catalogTokens := job.deliveredToolTokens(window)
	*budgeted = preparedContextBudget(window, budget, measurement, toolTokens, catalogTokens)
	bodyTokens := contextplan.Estimate(projected)
	before := bodyTokens + toolTokens
	job.preparedEstimate = before
	a.mu.Lock()
	manual := job.op.forceContextSummary
	a.mu.Unlock()
	forced := manual || job.nativeThreadSeed // summarize everything now
	a.log.Debug("message: context preparation budget observed", "module", "message",
		"operation_id", job.op.operationID, "conversation_id", job.cmd.ConversationID,
		"estimated_body_tokens", bodyTokens, "estimated_tool_tokens", toolTokens,
		"host_tool_catalog_tokens", catalogTokens, "host_tools_predicted_withheld", catalogTokens > 0 && toolTokens == 0,
		"estimated_input_tokens", before, "preparation_budget", window,
		"window_observed", observed != nil || measurement.Status == "observed", "usable_tokens", budget.UsableTokens,
		"reply_reserve_tokens", budget.ReplyReserveTokens, "manual", manual)
	if !budget.Viable && !forced && job.contextOverflow == nil {
		// The reserve is capped at half the window, so this needs an invalid
		// policy: automatic compaction is off for this request, and says so.
		a.logContextBudgetNotViable(job, measurement, window, budget)
		a.logPreparedContext(job, req, projected, checkpoint, "dispatch")
		return projected, nil
	}
	if job.keyframe != nil && !job.keyframe.sent && req.RequestSettings != nil && req.RequestSettings.ContextWindowTokens != nil {
		projected.Keyframe += fmt.Sprintf(" | Agent-configured context budget %d tokens; preparation uses %d tokens after applying any known provider input limit.", *req.RequestSettings.ContextWindowTokens, window)
		job.replaceUnsentHarnessKeyframe(&projected, projected.Keyframe)
		req.Keyframe = projected.Keyframe
	}
	automaticRequired := false
	if !forced {
		automaticRequired = a.observedContextSummaryRequired(job, checkpoint, policy, budget, measurement)
		automaticRequired = automaticRequired || job.contextOverflow != nil // the provider already rejected it
		automaticRequired = automaticRequired || job.handoff == handoffRejected || job.handoff == handoffSubmitted
		if !automaticRequired {
			a.logPreparedContext(job, req, projected, checkpoint, "dispatch")
			return projected, nil
		}
	}
	if automaticRequired && job.contextOverflow == nil && a.requestAutoHandoff(ctx, job, projected, window) {
		toolTokens, catalogTokens = job.deliveredToolTokens(window)
		*budgeted = preparedContextBudget(window, budget, measurement, toolTokens, catalogTokens)
		job.preparedEstimate = bodyTokens + toolTokens
		a.logPreparedContext(job, req, projected, checkpoint, "automatic_handoff")
		return projected, nil
	}
	var boundary uint64
	if job.handoff != handoffIdle {
		boundary, job.handoffBoundary = job.handoffBoundary, 0
		a.replaceControlledCompactionCard(job.op)
		job.handoff = handoffIdle
		a.mu.Lock()
		job.op.handoffInput, job.op.hostRequestedHandoff = "", false
		a.mu.Unlock()
	}
	if automaticRequired {
		a.log.Warn("message: automatic compaction using summary recovery", "module", "message", "operation_id", job.op.operationID, "effect", "controlled handoff unavailable, refused or over window")
	}
	keepTail := contextKeepTail(window, budget, toolTokens)
	if forced {
		keepTail = 0
	}
	selection, err := prepareContextSourcePlan(beforeHandoffBoundary(req, boundary), checkpoint, keepTail, automaticRequired)
	plan := selection.plan
	plan.HandoffBoundary = boundary
	a.logContextSummaryPlan(job, target, measurement, budget, bodyTokens, toolTokens, keepTail, selection, plan, err)
	if err != nil {
		return req, prepStep(prepStepPlanSource, err)
	}
	if strings.TrimSpace(plan.Source) == "" {
		if job.contextOverflow != nil {
			return req, job.contextOverflowNoSource()
		}
		projected.ContextPreparationNoEffect = &seam.ContextPreparationNoEffect{Target: target, ObservedAt: time.Now().UTC(), Manual: manual}
		a.log.Info("message: context summary preparation had no effect", "module", "message", "receipt", true,
			"operation_id", target.OperationID, seam.LogKeyTraceID, job.op.traceID, "conversation_id", target.ConversationID,
			"config_revision", job.op.configRevision.String(), "accepted_head_id", target.HeadID,
			"accepted_generation", target.Generation, "working_revision", target.WorkingRevision, "manual", manual,
			"observed_at", projected.ContextPreparationNoEffect.ObservedAt.Format(time.RFC3339Nano), "reason", "no_eligible_source")
		a.mu.Lock()
		job.op.forceContextSummary = false
		a.mu.Unlock()
		a.logPreparedContext(job, req, projected, checkpoint, "dispatch")
		return projected, nil
	}
	a.log.Info("message: compacting conversation context", "module", "message",
		"operation_id", job.op.operationID, "conversation_id", job.cmd.ConversationID,
		"estimated_input_tokens", before, "preparation_budget", window,
		"window_observed", observed != nil, "window_source", measurement.WindowSource,
		"measurement_source", measurement.MeasurementSource, "covered_generation", plan.CoveredGeneration,
		"covered_working_sequence", plan.CoveredWorkingSequence)
	kind := compactionKindLabel(manual, job.nativeThreadSeed, job.contextOverflow != nil)
	compactStarted, summaryBytes, brief := time.Now(), 0, briefShape{}
	card := newCompactionCard(job.policyStream, job.cmd.MessageID, compactionTitle(kind),
		fmt.Sprintf("preparing, %s of history to summarize", approxBytes(len(plan.Source))))
	job.summaryCard = card
	card.tick(3*time.Second, nil)
	a.log.Info("message: context compaction started", "module", "message", "receipt", true,
		"operation_id", job.op.operationID, seam.LogKeyTraceID, job.op.traceID, "conversation_id", job.cmd.ConversationID,
		"config_revision", job.op.configRevision.String(), "kind", kind, "source_bytes", len(plan.Source),
		"estimated_tokens_before", before, "preparation_budget", window, "live_card", card != nil)
	defer func() {
		job.summaryCard = nil
		outcome, cause := "done", ""
		switch {
		case resultErr == nil:
		case preparationCancelled(ctx, resultErr):
			outcome, cause = "cancelled", resultErr.Error()
		default:
			outcome, cause = "failed", resultErr.Error()
		}
		a.log.Info("message: context compaction ended", append([]any{"module", "message", "receipt", true,
			"operation_id", job.op.operationID, seam.LogKeyTraceID, job.op.traceID, "conversation_id", job.cmd.ConversationID,
			"kind", kind, "outcome", outcome, "cause", cause, "summary_bytes", summaryBytes, "duration_ms", time.Since(compactStarted).Milliseconds()},
			brief.attrs()...)...)
		switch outcome {
		case "done":
			card.finish(fmt.Sprintf("done, the history is replaced by a %s summary", approxBytes(summaryBytes)))
		case "cancelled":
			card.finish("")
			if errors.Is(resultErr, context.Canceled) { // not a Stop before a request was sent (cancelledPreparationOutcome)
				job.possibleProviderEffect = true // the summary requests were paid: the stopped turn commits like any turn that reached the provider
			}
		default:
			card.finish("failed, the conversation is unchanged: " + truncateCause(cause, 300))
		}
	}()
	outputTokens, err := contextSummaryOutputReserve(window)
	if err != nil {
		return req, prepStep(prepStepOutputReserve, err)
	}
	a.log.Info("message: context summary output reserve selected", "module", "message", "receipt", true,
		"operation_id", job.op.operationID, "decision", "reserve_summary_output", "cause", "minimum_2048_or_quarter_window",
		"window_tokens", window, "output_reserve_tokens", outputTokens, "input_budget_tokens", window-outputTokens)
	fitLimit := job.contextFitLimit(budget.Viable, budget.UsableTokens, window, outputTokens, req.MaxTokens)
	if selection.fallbackAttempted {
		keepTail = 0
	}
	summaryBudget := contextSummaryWindow(window, outputTokens, before, measurement, job.contextOverflow != nil, keepTail, fitLimit)
	a.log.Info("message: context summary request window selected", "module", "message", "receipt", true,
		"operation_id", job.op.operationID, "window_tokens", window, "summary_window_estimate_units", summaryBudget.Window,
		"estimate_per_provider_token", summaryBudget.Scale, "estimated_tokens_before", before, "source_bytes", len(plan.Source))
	var attempts []seam.OpaqueID
	defer func() { job.policySummary = nil }()
	summary, sent, attempts, err := a.summarizeContextSource(ctx, job, adapter, projected, plan, checkpoint,
		summaryBudget, outputTokens, before, observed, attempts, manual)
	if err != nil {
		return req, prepStep(prepStepSummarizeSource, err)
	}
	summaryBytes, brief = len(summary), checkBrief(summary, sentSummaryFormat(plan.SourceView, sent))
	if summary == "" {
		return req, errContextSummaryUnusable
	}
	created := seam.ContextCheckpoint{ID: seam.NewOpaqueID(), ConversationID: target.ConversationID,
		Method: seam.ContextSummaryMethod, Trigger: "auto-threshold",
		CoveredHeadID: target.HeadID, CoveredGeneration: plan.CoveredGeneration,
		SourceDigest: plan.SourceDigest, Summary: summary, CreatedByOperationID: target.OperationID,
		SummaryUsageAttemptIDs: attempts, CreatedAt: time.Now().UTC(), ModelWindow: observed,
		SummarizedTurns:       plan.SummarizedTurns,
		EstimatedTokensBefore: before}
	if manual {
		created.Trigger = "manual"
	} else if job.nativeThreadSeed {
		created.Trigger = "native_thread_start"
	}
	created.Trigger = job.contextOverflowTrigger(created.Trigger)
	if checkpoint != nil {
		created.ParentID = checkpoint.ID
	}
	if plan.CoveredWorkingSequence > 0 {
		created.WorkingOperationID, created.CoveredWorkingSequence = target.OperationID, plan.CoveredWorkingSequence
		created.SourceWorkingRevision = target.WorkingRevision
	}
	if created.CoveredGeneration != target.Generation {
		return req, prepStep(prepStepCoverageMismatch, fmt.Errorf("context preparation did not cover the accepted history head: summary covers generation %d, accepted head is generation %d", created.CoveredGeneration, target.Generation))
	}
	prepared, err := contextplan.Project(req, &created)
	if err != nil {
		return req, prepStep(prepStepProjectCheckpoint, err)
	}
	job.projectGoalPrompt(&prepared)
	candidate := prepared
	candidate.ContextCheckpointFact = created.HostFact()
	created.EstimatedTokensAfter = contextplan.Estimate(candidate) + toolTokens
	if !forced && created.EstimatedTokensAfter >= before {
		return req, errContextNotReduced
	}
	if created.EstimatedTokensAfter > fitLimit {
		return req, contextStillTooLarge{estimated: created.EstimatedTokensAfter, budget: fitLimit, window: window, route: req.Binding.RouteTypeID}
	}
	card.phase(fmt.Sprintf("writing the %s summary as the conversation's new starting point", approxBytes(len(summary))))
	if err := store.SaveContextCheckpoint(ctx, target, created); err != nil {
		return req, prepStep(prepStepSaveCheckpoint, fmt.Errorf("save prepared conversation context: %w", err))
	}
	job.preparedEstimate = created.EstimatedTokensAfter
	appendCompletedContextCheckpoint(job, &prepared, created)
	prepared.Keyframe = candidate.Keyframe
	a.mu.Lock()
	job.op.forceContextSummary = false
	a.mu.Unlock()
	a.recordSummaryCheckpoint(job.op, created, manual)
	if job.keyframe == nil || !job.keyframe.sent {
		prepared.Keyframe = strings.ReplaceAll(prepared.Keyframe, "context trimmed: unknown", "context compacted: yes; checkpoint "+string(created.ID))
		job.replaceUnsentHarnessKeyframe(&prepared, prepared.Keyframe)
	}
	if recovery := job.contextOverflow; recovery != nil {
		recovery.prepared = &overflowPreparation{checkpoint: created, budget: **budgeted, fitLimit: fitLimit,
			toolTokens: toolTokens, keyframe: prepared.Keyframe}
	}
	a.noteContextOverflowCompacted(ctx, job, created)
	a.log.Info("message: conversation context compacted", "module", "message", "operation_id", job.op.operationID,
		"conversation_id", target.ConversationID, "checkpoint_id", created.ID, "summary_bytes", len(summary),
		"summary_source_view", plan.SourceView, "source_bytes", len(plan.Source),
		"estimated_tokens_before", before, "estimated_tokens_after", created.EstimatedTokensAfter)
	a.warnIncompleteBrief(brief, "summary", "operation_id", job.op.operationID, "conversation_id", target.ConversationID,
		"checkpoint_id", created.ID, "kind", kind)
	a.logPreparedContext(job, req, prepared, &created, "dispatch")
	return prepared, nil
}
