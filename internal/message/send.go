package message

import (
	"context"
	"fmt"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
)

type admissionFunc func(context.Context, seam.SendCommand, seam.Accepted) (*seam.Accepted, error)
type workDecisionFunc func(context.Context, seam.SendCommand, seam.Accepted, seam.Outcome) (*seam.WorkAdmissionDecision, *seam.Accepted, error)

func (a *Authority) send(ctx context.Context, cmd seam.SendCommand, sink Sink, admit admissionFunc, decide workDecisionFunc) (sent seam.Accepted, err error) {
	operationID := seam.NewOpaqueID()
	// The trace is the turn unit's: inherited from a parent unit in ctx (nested
	// work), minted only at a root.
	ctx, turn := a.startTurn(ctx, operationID, cmd)
	traceID := seam.OpaqueID(turn.TraceID())
	providerTransferred := false
	// send ends the turn unless the operation took it (queued, or retained for a
	// later reconcile), in which case finalize does. End is deferred directly
	// inside so a panic is recorded on the turn and continues unchanged.
	defer func() {
		if providerTransferred {
			return
		}
		p := recover()
		settleUnqueuedTurn(turn, err)
		func() {
			defer turn.End(&err)
			if p != nil {
				panic(p)
			}
		}()
	}()
	if !a.beginSend() {
		failure := authorityClosedFailure()
		noteSendDecision(turn, seam.Accepted{Envelope: seam.Envelope{OperationID: operationID}, State: seam.AcceptanceRejected, Error: &failure}, "")
		return seam.Accepted{}, failure
	}
	defer a.admissionWG.Done()
	if err := bindMessageOwners(ctx, operationID); err != nil {
		return seam.Accepted{}, err
	}
	now := time.Now().UTC()
	causalID := seam.NewOpaqueID()
	if cmd.Origin != nil && cmd.Origin.Work != nil {
		cmd.OperationID, cmd.TraceID = operationID, traceID
		cmd.Causal.CausalID = causalID
		cmd.Causal.ParentOperationID = workParentOperation(cmd)
	}
	log := a.logWith(operationID, traceID)
	revision := a.configRevision
	var revisionErr error
	settings := a.generalSettings
	var settingsErr error
	// The atomic snapshot reader returns the revision and the settings from one
	// read, so a failure there is neither the revision reader's nor the general
	// settings reader's alone; the refusal names the snapshot (gormlin_bugs:291).
	admissionConfigRead := a.readAdmissionConfig != nil
	if admissionConfigRead {
		revision, settings, settingsErr = a.readAdmissionConfig(ctx)
	} else {
		revision, revisionErr = a.acceptanceRevision(ctx)
		if revisionErr == nil && a.readGeneralSettings != nil {
			settings, settingsErr = a.readGeneralSettings(ctx)
		}
	}
	markAcceptStage(ctx, "admission_config")

	env := seam.Envelope{
		SchemaVersion:  seam.SchemaAccepted,
		OperationID:    operationID,
		TraceID:        traceID,
		CreatedAt:      now,
		ConfigRevision: revision,
		Actor:          seam.ActorStandingAgent,
		Redaction:      seam.StandardRedaction(),
		Causal: seam.Causal{
			CausalID:           causalID,
			ParentOperationID:  workParentOperation(cmd),
			CommandID:          cmd.CommandID,
			ConversationID:     cmd.ConversationID,
			ConversationHeadID: cmd.ConversationHeadID,
			MessageID:          cmd.MessageID,
			MessageGeneration:  cmd.MessageGeneration,
			EmittedBy:          string(seam.ModuleMessage),
		},
	}
	if revisionErr != nil {
		return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, "config_revision", "live configuration revision", revisionErr)
	}
	if settingsErr != nil {
		step, input := "general_settings", "general settings snapshot"
		if admissionConfigRead {
			step, input = "admission_config", "live configuration snapshot"
		}
		return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, step, input, settingsErr)
	}
	// Route-pool choice and runtime acquisition may have effects. Reserve the
	// exact operation immediately before the first of those calls.
	if err := markMessageReservation(ctx, operationID); err != nil {
		return seam.Accepted{}, err
	}

	var binding seam.BindingCoordinate
	var provider providerSnapshot
	var routeModel *seam.RouteModelCoordinate
	var agentDefinition *seam.StandingAgentDefinition
	var typedErr *seam.TypedError
	var pooled *poolPick
	if cmd.RouteModel != nil {
		var selected currentRouteSelection
		selected, pooled = a.selectRouteForSend(ctx, &cmd, revision, settings, operationID, traceID)
		binding, provider, routeModel, typedErr = selected.binding, selected.provider, selected.choice, selected.failure
		revision, settings = selected.revision, selected.settings
		settingsErr = selected.settingsErr
		env.ConfigRevision = revision
		if typedErr == nil && settingsErr == nil {
			agentDefinition, typedErr = a.resolveStandingAgent(ctx, revision, &cmd)
		}
	} else {
		agentDefinition, typedErr = a.resolveStandingAgent(ctx, revision, &cmd)
		if typedErr == nil {
			binding, provider, typedErr = a.selectProvider(ctx, revision, cmd)
		}
	}
	markAcceptStage(ctx, "route_and_agent")
	if typedErr == nil && routeModel == nil {
		typedErr = expectedBindingFailure(cmd.ExpectedBinding, binding, provider)
	}
	if typedErr == nil {
		typedErr = expectedJobCredentialFailure(cmd.ExpectedCredentialReference, provider)
	}
	defer func() {
		if !providerTransferred {
			provider.release()
		}
	}()
	if settingsErr != nil {
		// A route refresh reads through the same atomic snapshot when it is
		// wired; only the settings-only reader fails into general_settings.
		step, input := "general_settings", "general settings snapshot for the current route"
		if a.readAdmissionConfig != nil {
			step, input = "admission_config", "live configuration snapshot for the current route"
		}
		return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, step, input, settingsErr)
	}
	if err := admitImageInput(cmd, provider.adapter, binding, routeModel); err != nil && typedErr == nil {
		typed := imageInputFailure(err)
		typedErr = &typed
	}
	var requestSettings *seam.ModelRequestSettings
	if typedErr == nil {
		// An unreadable saved preference is different from an unset preference.
		// Inheriting defaults here could change the effort or long-context billing.
		chatEffort := ""
		var endpoint seam.SurfaceEndpoint
		if cmd.Origin != nil {
			endpoint = cmd.Origin.Endpoint
			choices, ok := a.store.(seam.ConversationModelChoiceStore)
			if !ok {
				return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, "conversation_effort", "saved reasoning effort",
					fmt.Errorf("conversation effort preference reader is unavailable"))
			}
			var readErr error
			chatEffort, readErr = choices.ReadConversationEffortOverride(ctx, endpoint, cmd.ConversationID)
			if readErr != nil {
				return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, "conversation_effort", "saved reasoning effort", readErr)
			}
		}
		windowChoice, readErr := a.readWindowChoice(ctx, endpoint, cmd.ConversationID)
		if readErr != nil {
			return a.rejectUnavailableSend(ctx, cmd, env, sink, decide, log, "conversation_window", "saved context-window choice", readErr)
		}
		var captureErr error
		requestSettings, captureErr = seam.CaptureAcceptedModelRequestSettingsPool(settings, agentDefinition, advertisedEffortFor(binding, routeModel), chatEffort, pooled.poolEffort())
		if captureErr != nil {
			typed := modelRequestSettingsFailure(captureErr)
			typedErr = &typed
		} else {
			qualifyThinkingPreference(requestSettings, binding, routeModel)
			seam.ApplyAccountRequestPolicies(requestSettings, settings, binding.AccountID, windowChoice)
		}
	}
	permissionTier, tierErr := seam.ResolveConfiguredPermissionTier(settings, cmd.ConversationID, cmd.StandingAgentID, revision)
	if tierErr != nil && typedErr == nil {
		typed := permissionTierFailure(tierErr)
		typedErr = &typed
	}
	workspaceSelection, workspaceErr := admittedWorkspace(ctx, settings, a.workspaceRoot, a.workspaceReader, cmd.ConversationID)
	var operatorGrant *seam.OperatorGrantSnapshot
	if tierErr == nil && (workspaceErr == nil || cmd.OperatorGrant != nil || a.readDelegatedGrant != nil) {
		var grantErr error
		operatorGrant, grantErr = a.admitOperatorGrant(ctx, cmd, &permissionTier, &workspaceSelection)
		if grantErr == nil && operatorGrant != nil && len(operatorGrant.WorkerConstraints) > 0 && permissionTier.Tier != seam.PermissionTierFull {
			workspaceErr = nil // The inherited root, not the destination workspace, owns this scope.
		}
		if grantErr != nil && typedErr == nil {
			typed := operatorGrantFailure(grantErr)
			typedErr = &typed
		}
	}
	settings.WorkspaceRoot = workspaceSelection.Path
	if workspaceErr != nil && typedErr == nil {
		typed := workspaceFailure(workspaceErr)
		typedErr = &typed
	}
	admitted, hostDefs, roleErr := a.admitRole(cmd.StandingAgentID, agentDefinition)
	hostDefs = a.withJobsWorkerTools(hostDefs, tools.IsJobsWorker(cmd.Origin))
	if roleErr != nil && typedErr == nil {
		typedErr = roleErr
	}
	markAcceptStage(ctx, "request_settings")
	if typedErr != nil {
		return a.emitRejection(ctx, cmd, env, *typedErr, sink, decide, log, "validation")
	}

	// Admission: append to the unbounded FIFO; this never waits on dispatch.
	// The durable command carries the SAME host-minted operation, trace and
	// selected settings revision as its acceptance for GUI and work ingress.
	cmd.Envelope = env
	cmd.SchemaVersion = seam.SchemaSendCommand
	receiptID := seam.NewOpaqueID()
	op := &opState{turn: turn, configRevision: revision, permissionTier: permissionTier, operatorGrant: operatorGrant, workspaceRoot: settings.WorkspaceRoot, workspaceSource: workspaceSelection.Source, workspaceRevision: workspaceSelection.Revision, standingAgentID: cmd.StandingAgentID, conversationID: cmd.ConversationID, operationID: operationID, traceID: traceID, commandID: cmd.CommandID, binding: binding, routeModel: routeModel, generalSettings: settings, acceptedAt: now}
	op.usageMetadata, op.pooled = provider.metadata, pooled
	sink = &firstEventLogSink{down: sink, log: log, op: op}
	op.requestSettings = seam.CloneModelRequestSettings(requestSettings)
	op.hostGate = make(chan struct{})
	op.hostCallsChanged = make(chan struct{})
	job := &dispatchJob{cmd: cmd, binding: binding, routeModel: routeModel, provider: provider, sink: sink, op: op, acceptedAt: now,
		receiptID: receiptID, ready: make(chan struct{}), agentDefinition: agentDefinition, hostDefinitions: hostDefs, admitted: admitted}
	job.toolLoad = a.newToolLoad(op, hostDefs, cmd.Origin)

	if !a.admitAgainstRecovery(op) {
		typed := conversationBusyError("conversation already has an active operation or recovery mutation")
		return a.emitRejection(ctx, cmd, env, typed, sink, decide, log, "recovery")
	}
	env.Causal.RouteInstanceID = ptr(binding.RouteInstanceID)
	env.Causal.RouteGeneration = intPtr(binding.RouteGeneration)
	input := cmd.Input
	accepted := seam.Accepted{
		InboxItems:                     cmd.InboxBatch,
		Envelope:                       env,
		Input:                          &input,
		CommandID:                      cmd.CommandID,
		StandingAgentID:                cmd.StandingAgentID,
		ConversationID:                 cmd.ConversationID,
		ConversationHeadID:             cmd.ConversationHeadID,
		ExpectedConversationGeneration: cmd.ExpectedConversationGeneration,
		MessageID:                      cmd.MessageID,
		MessageGeneration:              cmd.MessageGeneration,
		SelectedBinding:                binding,
		SelectedRouteModel:             seam.CloneRouteModelCoordinate(routeModel),
		RequestSettings:                seam.CloneModelRequestSettings(op.requestSettings),
		PermissionTier:                 permissionTier,
		OperatorGrant:                  operatorGrant,
		ProviderSnapshot:               provider.acceptanceSnapshot(),
		Workspace:                      &workspaceSelection,
		AgentDefinition:                acceptedStandingAgent(agentDefinition),
		State:                          seam.AcceptanceAccepted,
		ReceiptID:                      receiptID,
		Provenance:                     acceptedProvenance(cmd),
	}
	// A panic in the admission callback ends this send in place: the operation
	// leaves the in-flight table (so the conversation is not left reserved) and
	// the panic continues unchanged. The conversation owner already closed its
	// own side of the admission.
	defer func() {
		if value := recover(); value != nil {
			if !providerTransferred {
				a.releaseUndispatched(op)
				turn.Set("released_on_panic", true) // nothing was queued or sent; the next send proceeds
			}
			panic(value)
		}
	}()
	accepted, existing, admissionErr := a.admitCurrentHead(ctx, job, accepted, admit, log)
	return a.finishSendAdmission(ctx, job, accepted, existing, admissionErr, decide, pooled, log, &providerTransferred)
}
