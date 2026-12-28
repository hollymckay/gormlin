package message

import (
	"context"
	"errors"
	"fmt"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"time"
)

// attemptModelRoute names the admitted attempt's model and route for the Palace
// writer stamp: the vendor model id, and "<route type>/<route instance>".
func attemptModelRoute(binding seam.BindingCoordinate) (model, route string) {
	if binding.RouteTypeID != "" || binding.RouteInstanceID != "" {
		route = string(binding.RouteTypeID) + "/" + string(binding.RouteInstanceID)
	}
	return binding.VendorModelID, route
}

// Each adapter invocation is its own accounting attempt, including tool loops.
func (a *Authority) dispatchUsageAttempt(ctx context.Context, job *dispatchJob, adapter seam.ProviderAdapter, req seam.DispatchRequest, sink seam.StreamSink) (returned seam.DispatchOutcome, returnedErr error) {
	// Sampling (sampling.go) is detached like the summary and never claims the live attempt.
	sampling := req.Purpose == seam.PurposeMCPSampling
	preparingContext := req.Purpose == seam.PurposeContextCompaction || sampling
	if preparingContext {
		previousID, previousEffect, previousEffectAt := job.currentUsageAttemptID, job.currentAttemptEffect, job.currentAttemptEffectAt
		previousModel, previousRoute := job.currentAttemptModel, job.currentAttemptRoute
		defer func() {
			job.currentUsageAttemptID, job.currentAttemptEffect, job.currentAttemptEffectAt = previousID, previousEffect, previousEffectAt
			job.currentAttemptModel, job.currentAttemptRoute = previousModel, previousRoute
		}()
	}
	job.currentAttemptEffect = false
	job.currentAttemptEffectAt = time.Time{}
	defer func() {
		if preparingContext || job.policySuspended || returnedErr == errChildBoundaryRescoped {
			return
		}
		// Adapters settle when the provider accepts the request; a completed turn qualifies those with no hook.
		delivered := returned.TerminalEventType == seam.StreamMessageCompleted
		if a.inboxSettlesAtFinalize(job, delivered, returned) || !delivered && a.cutBySteer(job.op) { // sent, not accepted (inbox_delivery.go), or cut by a steer
			return
		}
		cause := typedCauseType(returnedErr)
		if !isTypedError(returnedErr) && returned.Failure != nil {
			cause = typedCauseType(*returned.Failure)
		}
		if ctx.Err() == context.Canceled {
			cause = "cancelled_before_handoff"
		}
		a.settleInboxDispatch(ctx, job, delivered, cause)
	}()
	if !preparingContext {
		applyAcceptedModelSettings(&req, job)
	}
	if a.policyParks && job.policyRuntime != nil {
		if err := a.renewPolicyRuntime(ctx, job, &req); err != nil {
			started := false
			return seam.DispatchOutcome{Started: &started}, err
		}
		adapter = job.provider.adapter
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return cancelledPreparationOutcome("internal/message.dispatchWithUsage")
		}
		started := false
		return seam.DispatchOutcome{Started: &started}, err
	}
	job.currentAttemptEffect = false
	job.currentAttemptEffectAt = time.Time{}
	job.currentUsageAttemptID, job.currentAttemptModel, job.currentAttemptRoute = "", "", ""
	a.mu.Lock()
	if a.inFlight[job.op.operationID] == job.op && !sampling {
		job.op.attemptID = ""
	}
	a.mu.Unlock()
	canonicalWorking := req.WorkingTurns
	canonicalRequest := req
	if !preparingContext {
		outer := req
		job.policyOuterRequest = &outer
	}
	prepared, prepareErr := req, error(nil)
	resumingPrepared := job.policyPendingRequest != nil
	if resumingPrepared {
		prepared = *job.policyPendingRequest
		job.policyPendingRequest = nil
		prepared.Binding, prepared.RouteModel, prepared.Credential = req.Binding, req.RouteModel, req.Credential
		prepared.PermissionTier, prepared.WorkspaceRoot = req.PermissionTier, req.WorkspaceRoot
	} else {
		prepared, prepareErr = a.prepareProviderContext(ctx, job, adapter, req)
	}
	if prepareErr != nil {
		started := false
		job.noteContextPreparationFailure(prepareErr) // names an overflow recovery's compaction failure
		typed := contextPreparationFailure(prepareErr, job.usageAttemptIDs)
		a.logContextPreparationFailure(job, typed, prepareErr)
		return seam.DispatchOutcome{Started: &started, Failure: &typed}, typed
	}
	req = prepared
	if !preparingContext && job.handoff == handoffRequested {
		sink = handoffSink{}
	}
	hydrated, inputErr := req, error(nil)
	var images imageReplayReport
	if !resumingPrepared {
		hydrated, images, inputErr = a.hydrateImages(withLargeImagesRefused(ctx, job.largeImagesRefused), adapter, req, job.providerRejectedImages)
	}
	if inputErr != nil {
		if preparationCancelled(ctx, inputErr) {
			return cancelledPreparationOutcome("internal/message.dispatchWithUsage.image_preparation")
		}
		typed := imageInputFailure(inputErr)
		started := false
		a.log.Info("message: image input refused", "module", "message", "receipt", true,
			"effect", "the send is refused and the chat says why",
			"operation_id", job.op.operationID, "binding_id", job.binding.ModelBindingID,
			"code", typed.Code, "cause", inputErr)
		return seam.DispatchOutcome{Started: &started, Failure: &typed}, errors.Join(typed, inputErr)
	}
	req = hydrated
	// Pace future effects before usage admission; never replay a paid request.
	paceKey := providerKey(req.Binding)
	job.lastFailurePaced = false
	job.lastPacedRoute = paceKey
	paceErr := a.waitForProviderPace(ctx, job.op.operationID, paceKey)
	if paceErr != nil {
		if preparationCancelled(ctx, paceErr) {
			return cancelledPreparationOutcome("internal/message.dispatchWithUsage.provider_pace")
		}
		started := false
		return seam.DispatchOutcome{Started: &started}, paceErr
	}
	// hydrateImages returns detached content. Keep the operation-owned journal
	// as the canonical pointer so a queued correction append is visible to the
	// next request, then clone it only for the adapter snapshot below.
	req.WorkingTurns = canonicalWorking
	if a.usageStore == nil {
		if err := a.checkChildProviderInput(ctx, job, preparingContext, "before_attribution"); err != nil {
			started := false
			return seam.DispatchOutcome{Started: &started}, err
		}
		if a.live != nil {
			started := false
			return seam.DispatchOutcome{Started: &started}, errors.New("live control requires usage accounting")
		}
		req.WorkingTurns = hydrated.WorkingTurns
		if !preparingContext {
			req.HostTools = a.attachImageResultHydration(adapter, req, a.nativeHostTools(ctx, job, ""))
		}
		if !preparingContext && canonicalWorking != nil {
			job.finalWorkingStart = uint64(len(canonicalWorking.Turns))
		}
		if !preparingContext {
			job.freezeProviderPrompt(&req)
		}
		a.attachOutputMedia(job, adapter, &req)
		a.observeComputerUseScreenshotTrim(ctx, req, images, job.currentUsageAttemptID)
		result, err := a.dispatchWithoutUsage(ctx, job, adapter, req, sink, preparingContext)
		a.observeImageReplayAfterDispatch(ctx, req, images)
		job.lastProviderEndTurn = !preparingContext && err == nil && result.StopReason == seam.StopReasonEndTurn
		job.lastFailurePaced = a.observeProviderPace(paceKey, job.op.operationID, result, err)
		return result, err
	}
	admission, admissionErr := a.admitProviderBoundary(ctx, job, adapter, hydrated, canonicalRequest)
	if admissionErr != nil {
		if job.policySuspended {
			started := false
			return seam.DispatchOutcome{Started: &started}, admissionErr
		}
		if preparationCancelled(ctx, admissionErr) {
			return cancelledPreparationOutcome("internal/message.dispatchWithUsage.usage_admission")
		}
		typed := a.admissionFailure(job, admissionErr) // request_policy.go
		started := false
		return seam.DispatchOutcome{Started: &started, Failure: &typed}, admissionErr
	}
	attribution, id := admission.attribution, admission.attribution.AttemptID
	hydrated, adapter = admission.request, admission.adapter
	req = admission.request
	req.WorkingTurns = canonicalWorking
	canonicalRequest.Binding, canonicalRequest.RouteModel, canonicalRequest.Credential = req.Binding, req.RouteModel, req.Credential
	job.currentUsageAttemptID = id
	if err := a.checkChildProviderInput(ctx, job, preparingContext, "before_attribution"); err != nil {
		return a.endUnsentChildAttempt(ctx, job, id, err)
	}
	if err := a.attributeGoalUsage(ctx, job, id); err != nil {
		return a.endUnsentChildAttempt(ctx, job, id, err)
	}
	// The Palace writer stamp's model and route are the SAME binding the usage
	// attribution just admitted (no second lookup).
	job.currentAttemptModel, job.currentAttemptRoute = attemptModelRoute(attribution.SelectedBinding)
	if store, ok := a.store.(seam.InboxStore); ok && !preparingContext {
		ids := append(append([]seam.OpaqueID(nil), job.op.inboxStartItems...), job.inboxBoundaryItems...)
		if len(ids) != 0 {
			a.reportInboxWrite(ctx, job, "bind", store.BindInboxAttempt(ctx, ids, job.op.operationID, id))
		}
	}
	a.mu.Lock()
	if a.inFlight[job.op.operationID] == job.op && !sampling {
		job.op.attemptID = id
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.inFlight[job.op.operationID] == job.op && job.op.attemptID == id && !sampling {
			job.op.attemptID = ""
		}
		a.mu.Unlock()
	}()
	observer := a.newDispatchUsageObserver(job, req, id, preparingContext)
	var result seam.DispatchOutcome
	var err error
	streamedOut := &streamedOutput{}
	if !preparingContext {
		req.HostTools = a.attachImageResultHydration(adapter, req, a.nativeHostTools(tools.WithAttemptProvenance(ctx, job.currentAttemptModel, job.currentAttemptRoute), job, id))
	}
	req.WorkingTurns = cloneWorkingTurns(hydrated.WorkingTurns)
	req.UsageObserver = observer
	// Live controls qualify canonical accepted inputs, not a compacted prompt.
	canonicalRequest.UsageObserver = observer
	var hooks *seam.ProviderLiveControlHooks
	finishLive := func(seam.DispatchOutcome) {}
	var liveErr error
	if !preparingContext {
		hooks, finishLive, liveErr = a.beginLiveInvocation(job, attribution, canonicalRequest)
	}
	if liveErr != nil {
		started := false
		result.Started = &started
		err = liveErr
	} else {
		req.LiveControl = hooks
		if canonicalWorking != nil {
			job.finalWorkingStart = uint64(len(canonicalWorking.Turns))
		}
		if !preparingContext {
			job.freezeProviderPrompt(&req)
		}
		a.attachOutputMedia(job, adapter, &req)
		a.observeComputerUseScreenshotTrim(ctx, req, images, id)
		counted, streamed := countStreamedOutput(sink)
		streamedOut = streamed
		result, err = a.dispatchObservedModel(ctx, job, adapter, req, counted)
		if observer.preIssueErr != nil {
			// The adapter can replace the observer error with a transport error.
			// The observer owns the refusal and no effect marker was attempted.
			unsent, holdErr := a.endUnsentChildAttempt(ctx, job, id, observer.preIssueErr)
			finishLive(unsent)
			return unsent, holdErr
		}
		a.observeImageReplayAfterDispatch(ctx, req, images)
		var refused seam.UsageEffectRefusal
		if errors.As(err, &refused) && refused.NoEffectQualified() && !observer.effectAttempted {
			// The usage owner has stronger pre-effect evidence than an
			// adapter that omitted its Started observation on this return.
			started := false
			result.Started = &started
		}
		job.lastProviderEndTurn = err == nil && result.StopReason == seam.StopReasonEndTurn
		job.lastFailurePaced = a.observeProviderPace(paceKey, job.op.operationID, result, err)
		finishLive(result)
	}
	if !preparingContext {
		job.possibleProviderEffect = job.possibleProviderEffect || observer.effectAttempted
	}
	job.segmentProviderEffect = job.segmentProviderEffect || observer.effectAttempted // summary requests are paid too
	state, _ := classifyDispatchTerminal(result, err, ctx.Err(), observer.effectAttempted)
	reason := ""
	if observer.failure != nil {
		reason = "usage_capture_failed"
		err = errors.Join(err, observer.failure)
		state = seam.OutcomeInterrupted
	}
	capture, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if finishErr := a.usageStore.FinishAttempt(capture, id, seam.UsageAttemptResult{TerminalEvent: result.TerminalEventType, StopReason: result.StopReason, Outcome: string(state), Reason: reason, FinishedAt: time.Now().UTC(), NoEffectQualified: !observer.effectAttempted,
		HostEstimate: hostUsageEstimate(job, req, result, err, streamedOut, preparingContext, observer.effectAttempted)}); finishErr != nil {
		a.log.Error("message: usage finalization failed", "module", "usage", "operation_id", job.op.operationID, "attempt_id", id, "cause", finishErr)
		// A usage-log failure is marked so the surfaced result names the usage
		// log instead of the provider route (usage_log_error.go).
		err = errors.Join(err, asUsageLogFailure(fmt.Errorf("usage finalization: %w", finishErr)))
	}
	if !preparingContext {
		if retainErr := a.retainProviderParts(capture, job, canonicalWorking, result); retainErr != nil {
			err = errors.Join(err, retainErr)
		}
	}
	return result, err
}
