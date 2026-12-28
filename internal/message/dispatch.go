package message

import (
	"context"
	"errors"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// runDispatch performs dispatch steps 4-8 for one admitted
// job: resolve credential, dispatch, classify, commit or record.
func (a *Authority) runDispatch(job *dispatchJob) {
	defer func() { job.provider.release() }()
	if job.policyRestore != nil {
		a.runPolicyRestore(job)
		return
	}
	op := job.op
	cmd := job.cmd
	binding := job.binding
	log := a.logWith(op.operationID, op.traceID)
	timing := seam.Timing{AcceptedAt: job.acceptedAt}

	if a.recordCancelledBeforeStart(job, op, timing, log) {
		return
	}

	dispatchCtx, cancelCause := dispatchToolContext(a, job)
	cancel := func() { cancelCause(context.Canceled) }
	a.mu.Lock()
	op.cancelFunc = cancel
	op.cancelCauseFunc = cancelCause
	cancelled, cause := op.cancelRequested, op.cancellationCause
	a.mu.Unlock()
	if cancelled {
		cancelCause(cause)
		if a.recordCancelledBeforeStart(job, op, timing, log) {
			return
		}
	}
	defer cancel()
	if failure := a.checkWorkOperatorGrant(dispatchCtx, job); failure != nil {
		stamp(&timing)
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, *failure, timing, nil, "", log)
		return
	}
	a.applyFullAuthorityCatalog(dispatchCtx, job)
	dispatchCtx = a.captureSkillContext(dispatchCtx, job)
	if captureErr := job.op.goalCaptureErr; captureErr != nil {
		// A paused, stopped or out-of-budget goal holds its work. Any other
		// capture failure is attribution only: the request is sent and simply
		// not counted against a goal (gormlin:189 #7, gormlin:199).
		if goalID, state, held := seam.GoalNotActiveOf(captureErr); held {
			stamp(&timing)
			a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, seam.GoalNotActiveHold(goalID, state), timing, nil, "", log)
			return
		}
		logGoalCaptureContinued(log, job, captureErr) // goal_capture_continued.go
	}

	// A credential failure here is written once, as the turn's own event (an
	// operator-attention failure, so ERROR); no separate line repeats it.
	resolver := job.provider.resolver
	if resolver == nil {
		job.op.turn.Set("decision_point", "route_selection")
		typedErr := seam.TypedError{
			Code: seam.CodeCredentialUnavailable, Phase: seam.PhaseCredential,
			Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
			Resumption: seam.ResumptionManual, Presentation: seam.PresentationOperatorAttention,
			Message: "Credential access is not configured for the selected account. Check this account's provider setup in Admin.",
			UnderlyingCause: seam.UnderlyingCause{Source: "internal/message", Type: "resolver_not_registered",
				Message: string(binding.ModelBindingID)},
		}
		stamp(&timing)
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, typedErr, timing, nil, "", log)
		return
	}

	handle, err := resolver.Resolve(dispatchCtx)
	if err != nil {
		job.op.turn.Set("decision_point", "route_selection")
		typedErr := seam.TypedError{
			Code: seam.CodeCredentialUnavailable, Phase: seam.PhaseCredential,
			Retryability: seam.RetryExplicitPolicyOnly, Fallback: seam.FallbackNever,
			Resumption: seam.ResumptionManual, Presentation: seam.PresentationOperatorAttention,
			Message: "Gormlin could not load the selected account's credentials. Check this account's provider setup in Admin.",
			UnderlyingCause: seam.UnderlyingCause{Source: "seam.CredentialResolver", Type: "resolve_failed",
				Message: err.Error()},
		}
		stamp(&timing)
		// actual_binding stays null: dispatch never began.
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, typedErr, timing, nil, "", log)
		return
	}

	adapter := job.provider.adapter
	if adapter == nil {
		// The accepted job must carry the adapter chosen during admission.
		typedErr := seam.TypedError{
			Code: seam.CodeBindingMissing, Retryability: seam.RetryNever,
			Fallback: seam.FallbackNever, Resumption: seam.ResumptionNone,
			Presentation: seam.PresentationUserAction,
			Message:      "accepted provider adapter is unavailable for this binding",
		}
		stamp(&timing)
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, typedErr, timing, nil, "", log)
		return
	}

	// Credential resolution can wait; read the durable snapshot afterwards so
	// a queued or delayed command is sent on the current head (history.go).
	history, historyErr := a.loadDispatchHistory(dispatchCtx, &job.cmd, true, log)
	if historyErr != nil {
		stamp(&timing)
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, *historyErr, timing, nil, "", log)
		return
	}
	cmd = job.cmd // the head may have moved to the current one
	a.ensurePersonalPalaceDatabase(dispatchCtx, job)
	goalControlHistory := a.replayGoalControlHistory(dispatchCtx, history, cmd)

	control, continuationErr := a.continuationControl(dispatchCtx, job, history, handle, log)
	if continuationErr != nil {
		stamp(&timing)
		a.recordNonCompleted(job, nil, handle, seam.DispatchOutcome{}, *continuationErr, timing, nil, "", log)
		return
	}
	streamID := seam.NewOpaqueID()
	a.mu.Lock()
	if op.cancelRequested {
		a.mu.Unlock()
		typedErr := a.classifier.Classify(dispatchCtx, seam.ClassificationEvidence{
			Phase: seam.PhaseCancellation, Outcome: seam.OutcomeCancelled,
		})
		stamp(&timing)
		a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, typedErr, timing, nil, "", log)
		return
	}
	op.dispatchStarted = true
	a.mu.Unlock()
	a.notifyWork(op.conversationID) // queued -> running
	dispatchStartedAt := time.Now().UTC()
	timing.DispatchStartedAt = &dispatchStartedAt
	job.dispatchStartedAt = timing.DispatchStartedAt
	log.Info("message: dispatch starting", "decision_point", "route_selection",
		"account_id", binding.AccountID, "route_instance_id", binding.RouteInstanceID)
	if a.journal != nil {
		// The journal marker is the last durable boundary before usage/provider
		// work. A marker failure is terminal for this attempt; do not run a
		// provider call without the corresponding lifecycle evidence.
		if err := a.journal.MarkDispatchStarted(dispatchCtx, op.operationID); err != nil {
			typedErr := typedErrorFromJournal(err)
			stamp(&timing)
			a.recordNonCompleted(job, nil, nil, seam.DispatchOutcome{}, typedErr, timing, nil, "", log)
			return
		}
	}

	wrapped := newSequencedSink(job.sink, job.op.configRevision, op, cmd, streamID)
	working := seam.WorkingTurnSequence{Turns: []seam.WorkingTurn{{Sequence: 0, Role: seam.WorkingTurnUser, Content: cloneContent(cmd.Input)}}}
	var workingTurns *seam.WorkingTurnSequence
	ordinaryWorking := binding.ExecutionMode == seam.ExecutionModeOrdinary && a.live != nil
	if ordinaryWorking {
		workingTurns = &working
	}
	job.working = workingTurns
	providerCommand := cmd
	providerCommand.Envelope = envelopeFor(job.op.configRevision, op, cmd, cmd.SchemaVersion)
	a.resolveEffortFromLateObservation(dispatchCtx, job, log)
	settings := seam.CloneModelRequestSettings(op.requestSettings)
	if settings == nil {
		settings = seam.CaptureModelRequestSettings(op.generalSettings)
		seam.ApplyAccountRequestPolicies(settings, op.generalSettings, binding.AccountID, "")
	}
	req := seam.DispatchRequest{Command: providerCommand, History: history, WorkingTurns: workingTurns,
		AssignedWorktree:      op.assignedWorktree(),
		GoalInstructions:      acceptedGoalInstructions(op.goalExecution),
		SkillsIndex:           skillsIndex(job.skills),
		RelatedGoalContext:    cloneRelatedGoalContexts(op.relatedGoalContext),
		HostGoalControlEvents: op.goalControlEvents, HostGoalControlHistory: goalControlHistory,
		Binding: binding, RouteModel: seam.CloneRouteModelCoordinate(job.routeModel), Credential: handle, StreamID: streamID, Continuation: control,
		AgentDefinition: job.agentDefinition, RequestSettings: settings, ReasoningEffort: settings.Effort,
		MaxTokens: settings.MaxTokens, Temperature: settings.Temperature, WorkspaceRoot: op.workspaceRoot,
		PermissionTier: op.permissionTier}
	job.setHarnessKeyframe(&req, a.harnessKeyframe(dispatchCtx, time.Now(), history, cmd.ConversationID, binding,
		job.routeModel, op.permissionTier, settings.Effort, op.generalSettings.ContextCompaction, settings.ContextWindowTokens,
		requestContextBudget(job, req)))
	appendRelatedGoalPrompt(job, &req)
	a.addAutomaticPalaceContext(dispatchCtx, job, &req)
	a.applyCompactionIntent(job, &req)
	outcome, responseParts, dispatchErr := a.dispatchProviderRounds(dispatchCtx, job, adapter, req, wrapped, &working, ordinaryWorking)
	if job.policySuspended {
		endSuspendedTurn(job, time.Now()) // the durable park stays resumable; only this process's segment ends
		return
	}

	a.finishProviderDispatch(dispatchCtx, job, wrapped, handle, outcome, responseParts, dispatchErr, timing)
}

func (a *Authority) finishProviderDispatch(dispatchCtx context.Context, job *dispatchJob, wrapped *sequencedSink, handle seam.CredentialHandle,
	outcome seam.DispatchOutcome, responseParts []seam.ContentBlock, dispatchErr error, timing seam.Timing) {
	op, binding, streamID := job.op, job.binding, wrapped.streamID
	log := a.logWith(op.operationID, op.traceID)
	// Actual provider coordinates are resolved from the last effect snapshot by
	// receipt publication; the accepted selection remains original provenance.
	actual := binding
	terminalOutcome, phase := classifyDispatchTerminal(outcome, dispatchErr, dispatchCtx.Err(), job.possibleProviderEffect)
	providerEffect := job.possibleProviderEffect || (outcome.Started != nil && *outcome.Started)
	if outcome.Started == nil && op.dispatchStarted {
		providerEffect = true
	}
	job.possibleProviderEffect = providerEffect
	if terminalOutcome != seam.OutcomeCompleted && providerEffect {
		job.partialContent = append([]seam.ContentBlock(nil), responseParts...)
		job.partialToolCalls = append([]seam.ToolCall(nil), outcome.ToolCalls...)
	}

	stamp(&timing)
	lastSeq := wrapped.lastSequence()
	if terminalOutcome == seam.OutcomeCompleted {
		var response *seam.Content
		if len(responseParts) > 0 {
			response = &seam.Content{Blocks: responseParts}
		}
		a.commitCompleted(job, actual, handle, outcome, timing, lastSeq, streamID, response, log)
		return
	}

	cause := a.hostShutdownCause(op, terminalOutcome, a.stopAfterSteer(op, dispatchCause(dispatchErr, dispatchCtx)), log)
	typedErr := a.classifier.Classify(dispatchCtx, seam.ClassificationEvidence{
		Phase: phase, Outcome: terminalOutcome, Binding: &actual,
		TerminalEventType: outcome.TerminalEventType, Evidence: outcome.Evidence, Cause: cause,
	})
	if dispatchFailureWins(outcome, dispatchCtx.Err()) {
		typedErr = *outcome.Failure
	} else if terminalOutcome != seam.OutcomeCancelled {
		typedErr = hostSinkFailure(typedErr, dispatchErr)
		typedErr = usageLogFailure(typedErr, dispatchErr) // names the usage log, never the provider route
		var ended seam.TypedError
		if errors.As(dispatchErr, &ended) && ended.UnderlyingCause.Type == seam.CauseChatGPTSignInAgain {
			typedErr = ended // also between two requests of one turn: it says how to go on
		}
	}
	if terminalOutcome == seam.OutcomeFailed && phase == seam.PhaseValidation &&
		outcome.Started != nil && !*outcome.Started && !job.possibleProviderEffect {
		typedErr = preflightDispatchFailure(dispatchErr, cause)
	}
	if terminalOutcome == seam.OutcomeFailed && phase == seam.PhaseValidation && isUnqualifiedSummaryBudget(dispatchErr) {
		// Prior summary attempts may have had paid effects, but this refusal
		// is a host validation result rather than a lost provider stream.
		var held seam.TypedError
		if errors.As(dispatchErr, &held) {
			typedErr = held
		}
	}
	var actualPtr *seam.BindingCoordinate = &actual
	if outcome.Started != nil && !*outcome.Started && !job.possibleProviderEffect {
		actualPtr = nil
	}
	a.recordNonCompleted(job, actualPtr, handle, outcome, typedErr, timing, lastSeq, streamID, log)
}
