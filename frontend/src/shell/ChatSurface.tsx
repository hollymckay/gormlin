import { useModelPickerPrefs } from './useModelPickerPrefs';
import type { Dispatch, ReactNode, SetStateAction } from 'react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useConversationControllers } from './useConversationControllers';
import { useConversationWorkspaceDialog } from './useConversationWorkspaceDialog';
import { useChildResultNavigation } from './useChildResultNavigation';
import { useWorkspacePanels } from './useWorkspacePanels';
import type { useComposerModelPicker } from './useComposerModelPicker';
import { useEffortChipMutation } from './useEffortChipMutation';
import { useAccessTierMutation } from './useAccessTierMutation';
import { useLayoutToolCalls } from './useLayoutToolCalls';
import { useTranscriptLinks } from './useTranscriptLinks';
import { useUsageDialog } from './useUsageDialog';
import type { ComposerChipState } from './composerChipState';
import type { StageTab } from './Stage';
import { SurfaceErrorBoundary } from './SurfaceErrorBoundary';
import { ChatTabStrip } from './ChatTabStrip';
import { useSavedTabRetry } from './useSavedTabRetry';
import { useChatStateDiagnostics } from './useChatStateDiagnostics';
import { useChatFirstPaint } from './useChatFirstPaint';
import { Transcript } from './Transcript';
import type { TranscriptBranchRequest } from './TranscriptMessageActions';
import { TranscriptViewport } from './TranscriptViewport';
import { olderTranscriptHistory } from './TranscriptOlderHistory';
import { TranscriptLocalNotice } from './TranscriptLocalNotice';
import { ProviderWaitNotice } from './ProviderWaitNotice';
import { branchEmptyMessage } from './branchEmptyMessage'; import { useModelStep } from './ModelNeeded';
import { PendingInbox } from './PendingInbox';
import { DetachedDraftRecovery } from './DetachedDraftRecovery';
import { representedInboxIDs } from './transcriptPresentation';
import { TranscriptImageErrors } from './TranscriptImageErrors';
import { ChatDropOverlay } from './ChatDropOverlay';
import { useChatFileDrop } from './useChatFileDrop';
import { ChildResultCaptureRefusalRows } from './ChildResultCaptureRefusalRows';
import { ChildResultLabelSource } from './childResultLabels';
import { Composer, type ComposerFocusObservation } from './Composer';
import { RunInBackgroundButton, RunInBackgroundNote } from './RunInBackground';
import type { ComposerImageInput } from './composerInterface';
import type { PermissionTier } from '../bridge/permissionTierProjection';
import { UsageStrip } from './UsageStrip';
import { RecoveryPanel } from '../recovery/RecoveryPanel';
import { OrphanRecoveryPanel } from '../recovery/OrphanRecoveryPanel';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { useDisplayDefaults, useDisplayDefaultsLoader } from './displayDefaults';
import { useTurnRoutes } from './useTurnRoutes';
import { selectedAccountNotice } from './selectedAccountNotice';
import { imageOutputNotice } from './imageOutputNotice';
import { sameRouteModelSelection } from './routeModelChoice';
import { retiredModelFailureOperations } from './retiredModelFailure';
import { waitingReplyFor } from './conversationWaitingReply';
import { withParkedRuling } from './parkedWaitingReply';
import { usePolicyParks } from '../control-plane/usePolicyParks';
import { usePlanSurface } from './usePlanSurface';
import { PlanSurfaceContext } from './planSurface';
import { ChatGoals } from './GoalPanel';
import { useActiveGoal } from './useActiveGoal';
import { useStableInboxView } from './useStableInboxView';
import { useModelPriceRefresh } from './useModelPriceRefresh';
import { landOnAutoSetup } from '../admin/RoutePoolsDecisionModel';

type Controller = ReturnType<typeof useConversationControllers>;
type ModelPicker = ReturnType<typeof useComposerModelPicker>;

export interface ChatSurfaceProps {
  compact: boolean;
  host: Controller;
  runConversationAction: (action: Promise<unknown>) => void;
  repository: ReturnType<typeof useConversationWorkspaceDialog>;
  workflowError: string | null;
  linkError: string | null;
  pasteError: string | null;
  setPasteError: Dispatch<SetStateAction<string | null>>;
  announce: (priority: 'assertive' | 'polite', message: string) => void;
  modelPicker: ModelPicker;
  usage: ReturnType<typeof useUsageDialog>;
  effortMutation: ReturnType<typeof useEffortChipMutation>;
  controlPanels: ReturnType<typeof useWorkspacePanels>;
  childNavigation: ReturnType<typeof useChildResultNavigation>;
  transcriptContentRevision: string;
  renderToolCall: ReturnType<typeof useLayoutToolCalls>;
  openTranscriptLink: ReturnType<typeof useTranscriptLinks>;
  effectiveRouteChoice: Controller['selectedRouteModel'];
  modelChip: string;
  effortLevel: ComposerChipState['effortLevel'];
  effortOverride: ComposerChipState['effortOverride'];
  effortSource: ComposerChipState['effortSource'];
  effortOptions: ComposerChipState['effortOptions'];
  accessTier: ComposerChipState['accessTier'];
  defaultPermissionTier: Controller['defaultPermissionTier'];
  openStage: (tab: StageTab) => void;
  openConversation: (id: string) => Promise<void>;
  imageInput?: ComposerImageInput;
}
export function ChatSurface({
  compact, host, runConversationAction, repository, workflowError, linkError, pasteError, setPasteError, announce,
  modelPicker, usage, effortMutation, controlPanels, childNavigation,
  transcriptContentRevision, renderToolCall, openTranscriptLink, effectiveRouteChoice,
  modelChip, effortLevel, effortOverride, effortSource, effortOptions, accessTier, defaultPermissionTier, openStage, openConversation,
  imageInput,
}: ChatSurfaceProps) {
  const conversationId = host.activeId ?? undefined;
  const accessMutation = useAccessTierMutation(host.client, host.activeId ?? '', announce);
  const retiredFailureScan = useRef<{ conversationId: string | undefined; seeded: boolean; seen: Set<string> }>({
    conversationId, seeded: false, seen: new Set()
  });
  useEffect(() => {
    const scan = retiredFailureScan.current;
    if (scan.conversationId !== conversationId) {
      scan.conversationId = conversationId; scan.seeded = false; scan.seen.clear();
    }
    const fresh = retiredModelFailureOperations(host.messages).filter((id) => !scan.seen.has(id));
    for (const id of fresh) scan.seen.add(id);
    if (scan.seeded && fresh.length > 0) void modelPicker.load();
    scan.seeded = true;
  }, [conversationId, host.messages, modelPicker.load]);
  const pickerPrefs = useModelPickerPrefs(host.client, Boolean(host.ready)); const modelStep = useModelStep(host, controlPanels.openSetup);
  const goalCoordinate = host.ready ? host.active?.coordinate ?? null : null;
  const activeGoal = useActiveGoal(host.client, Boolean(host.ready), goalCoordinate, transcriptContentRevision);
  const planSurface = usePlanSurface(host.client, Boolean(host.ready), conversationId, transcriptContentRevision,
    accessTier ?? null, defaultPermissionTier ?? null, (text) => host.send(text, false), activeGoal.refresh, activeGoal.goal?.spec.objective ?? null);
  const chatTabs = host.tabs;
  const savedHistory = host.active?.history ?? null;
  const history = host.active?.hydrated || savedHistory?.olderFailure === 'refresh' ? savedHistory : null;
  const olderHistory = conversationId ? olderTranscriptHistory(history,
    (signal) => host.journal.loadOlderHistory(conversationId, signal), () => host.refreshHistory(conversationId), (scrolledUp) => host.journal.watchReader(conversationId, scrolledUp)) : undefined;
  const focusReporter = useMemo(() => createUIEventReporter((event) => host.client.uiEvent(event)), [host.client]);
  useEffect(() => () => focusReporter.dispose(), [focusReporter]);
  useChatFirstPaint(host.client, host.ready, { activeId: host.activeId, hydrated: host.active?.hydrated === true, messages: host.messages.length,
    settled: host.tabsSettled, stateError: host.windowStateError, unavailable: host.unavailableTabs }, host.active?.attachment?.endpoint_id);
  useDisplayDefaultsLoader(host.client, Boolean(host.ready));
  const displayDefaults = useDisplayDefaults();
  const inbox = useStableInboxView(host.inbox, host.activeId, host.active);
  const represented = useMemo(() => representedInboxIDs(host.messages), [host.messages]);
  const turnRoutes = useTurnRoutes(host.client, conversationId, host.messages);
  const waiting = useMemo(() => waitingReplyFor(host.active, host.operations, modelPicker.options), [host.active, host.operations, modelPicker.options]);
  const parks = usePolicyParks(host.client, waiting !== null);
  const waitingReply = useMemo(() => withParkedRuling(waiting, conversationId, parks.page?.items), [waiting, conversationId, parks.page?.items]);
  const accountNotice = selectedAccountNotice(host.providerTopology.view, effectiveRouteChoice?.account_id);
  const selectedOption = effectiveRouteChoice ? modelPicker.options.find((option) => option.routeModel && sameRouteModelSelection(option.routeModel, effectiveRouteChoice)) : undefined;
  const imageNotice = imageOutputNotice(host.providerTopology.view, effectiveRouteChoice?.account_id, selectedOption?.capabilities);
  const routeName = useCallback((accountId: string, routeId: string) => {
    const option = modelPicker.options.find((item) => item.accountId === accountId && item.routeId === routeId);
    return option?.shortname && option.routeLabel ? `${option.shortname} / ${option.routeLabel}` : undefined;
  }, [modelPicker.options]);
  const reportFocusObservation = useCallback((observation: ComposerFocusObservation): void => focusReporter.report({
    level: 'debug', event: 'shell.focus.observe', surface: 'shell', fields: { ...observation },
  }), [focusReporter]);
  const renderUsageStrip = useCallback((settings: ReactNode) => <UsageStrip {...usage.stripProps}
    composerSettings={settings} onUsageDetail={usage.open} detailButtonRef={usage.triggerRef} />, [usage.open, usage.stripProps, usage.triggerRef]);
  const onComposerSend = useCallback((text: string, interrupt?: boolean) => {
    if (text.trim() === '/new' && host.images.length === 0) {
      host.setDraft(''); runConversationAction(host.create()); announce('polite', 'New conversation'); return true;
    }
    return host.send(text, interrupt);
  }, [announce, host.create, host.images.length, host.send, host.setDraft, runConversationAction]);
  const onComposerStop = useCallback(() => { void host.inbox.stop(); }, [host.inbox]);
  const onComposerImageFeedback = useCallback((message: string | null) => { setPasteError(message); if (message) announce('assertive', message); }, [announce, setPasteError]);
  const onComposerAccessChange = useCallback((tier: PermissionTier | null) => accessMutation.apply(tier, accessTier),
    [accessMutation.apply, accessTier]);
  const onComposerOpenAdmin = useCallback(() => controlPanels.onOpenAdmin('integrations'), [controlPanels.onOpenAdmin]);
  const besideSend = useMemo(() => <RunInBackgroundButton conversationId={conversationId} surface="chat" />, [conversationId]);
  const fieldNote = useMemo(() => <RunInBackgroundNote conversationId={conversationId} />, [conversationId]);
  const refreshModelPrices = useModelPriceRefresh(modelPicker.options, modelPicker.load);
  // Opening the model menu reads Auto again: an Auto that could not run has no row, so nothing else would notice it can now.
  // A model list or saved choice that could not be read is read again here too; the chat never asks the person to.
  const openModelPicker = useCallback((): void => {
    refreshModelPrices(); modelPicker.refreshAuto();
    if (modelPicker.error || modelPicker.inventoryRefreshNotice) void modelPicker.load();
    if (host.chatModelsError) void host.refreshChatModels().catch(() => undefined);
    if (host.active?.modelChoiceProjectionInvalid) void host.refreshTranscript(conversationId).catch(() => undefined);
  }, [conversationId, host.active?.modelChoiceProjectionInvalid, host.chatModelsError, host.refreshChatModels, host.refreshTranscript,
    modelPicker.error, modelPicker.inventoryRefreshNotice, modelPicker.load, modelPicker.refreshAuto, refreshModelPrices]);
  // Host bookkeeping is not drawn in the chat: each cause goes to the diagnostic log once, and the reads run again by themselves.
  useChatStateDiagnostics(conversationId, {
    'chat.state.conversation_stale': host.active?.stale,
    'chat.state.model_choice_unverified': host.active?.modelChoiceProjectionInvalid === true && 'saved model choice could not be read',
    'chat.state.model_list_failed': modelPicker.error,
    'chat.state.model_inventory_reused': modelPicker.inventoryNotice,
    'chat.state.model_inventory_unread': modelPicker.inventoryRefreshNotice,
    'chat.state.chat_models_failed': host.chatModelsError,
    'chat.state.usage_detail_not_ready': usage.notReadyNotice && 'usage detail was asked for before the host connected',
    'chat.state.saved_tabs_unread': host.windowStateError,
    'chat.state.saved_tabs_unopened': host.unavailableTabs.map((tab) => `${tab.id}: ${tab.reason}`).join('; '),
  });
  useSavedTabRetry(host.catalog, host.activeId, host.windowStateError, host.unavailableTabs.map((tab) => tab.id),
    host.retryWindowState, host.retrySavedTab);
  const setUpAuto = useCallback((): void => {
    controlPanels.onOpenAdmin('integrations');
    // Registered after Admin's own focus move for the same frame, so focus ends on Auto's setup.
    requestAnimationFrame(() => landOnAutoSetup());
  }, [controlPanels.onOpenAdmin]);
  const setModelDefault = useCallback((): void => {
    if (!effectiveRouteChoice) return;
    const choice = effectiveRouteChoice;
    void host.client.conversationModelDefaultSet(choice).then(() => {
      announce('polite', `Default model for new chats: ${choice.vendor_model_id}`);
      void host.client.uiEvent({ level: 'info', event: 'composer.model_default.set', surface: 'chat', cause: 'composer_model_menu',
        fields: { decision: 'applied', model: choice.vendor_model_id } }).catch(() => undefined);
    }).catch((cause: unknown) => {
      const detail = cause instanceof Error ? cause.message : 'The host did not acknowledge the change.';
      announce('assertive', `Could not set the default model. ${detail}`);
      void host.client.uiEvent({ level: 'warn', event: 'composer.model_default.set_failed', surface: 'chat', cause: 'config_write_failed',
        fields: { decision: 'failed', model: choice.vendor_model_id } }).catch(() => undefined);
    });
  }, [announce, effectiveRouteChoice, host.client]);
  const drop = useChatFileDrop((files) => {
    const capture = host.captureImageChooser();
    if (capture === null) {
      const message = 'Files can be attached once a conversation is open and the host is ready.';
      setPasteError(message); announce('assertive', message); return;
    }
    setPasteError(host.addImageFiles(files, capture));
  });
  const branchConversation = useRef(host.branch); branchConversation.current = host.branch;
  const onBranch = useCallback((request: TranscriptBranchRequest) => {
    if (conversationId) runConversationAction(branchConversation.current(conversationId, request));
  }, [conversationId, runConversationAction]);
  const transcriptNotices = useMemo(() => <>
    {host.active?.branchNotice && <TranscriptLocalNotice message={host.active.branchNotice} kind="success" action="Dismiss" onAction={host.dismissBranchNotice} />}
    {linkError && <TranscriptLocalNotice message={linkError} />}
    {workflowError && <TranscriptLocalNotice message={workflowError} />}{pasteError && <TranscriptLocalNotice message={pasteError} />}
    {modelPicker.choiceError && <TranscriptLocalNotice message={modelPicker.choiceError} />}
    {accountNotice && <TranscriptLocalNotice message={accountNotice} action="Open Admin" onAction={() => openStage('admin')} />}
    {effortMutation.error && <TranscriptLocalNotice message={effortMutation.error} />}
    {usage.stripProps.cacheSpike && <TranscriptLocalNotice message={usage.stripProps.cacheSpike} action="Show usage receipts" onAction={usage.open} />}
    <ProviderWaitNotice operations={host.active?.liveOperations} routeName={routeName} />
    <PendingInbox control={{ ...inbox, chips: inbox.chips.filter((chip) => !represented.has(chip.item.item_id)) }} />
    <TranscriptImageErrors images={host.images} onRetry={host.retryImage} />
    <ChildResultCaptureRefusalRows key={conversationId ?? 'no-active-conversation'} client={host.client} parentConversationId={conversationId} />
    <RecoveryPanel client={host.client} ready={host.activeReady} operations={host.operations} onAdopted={host.refreshTranscript} />
    <OrphanRecoveryPanel client={host.client} ready={host.activeReady} coordinate={host.active?.coordinate ?? null} dispatches={host.active?.dispatches ?? []}
      qualifiedLiveOperationIds={host.active?.liveOperations.map((operation) => operation.operation_id)} onReleased={host.refreshTranscript} />
    {childNavigation.childResultPanel}
  </>, [host.active?.branchNotice, host.active?.liveOperations, host.active?.coordinate, host.active?.dispatches, host.dismissBranchNotice,
    host.images, host.retryImage, host.client, host.activeReady, host.operations, host.refreshTranscript, linkError, workflowError, pasteError,
    modelPicker.choiceError, accountNotice, openStage, effortMutation.error, usage.stripProps.cacheSpike, usage.open, routeName,
    inbox, represented, conversationId, childNavigation.childResultPanel]);
  return (
    <SurfaceErrorBoundary surface="chat">
    <PlanSurfaceContext.Provider value={planSurface}>
    <div className="layout__chat-surface" data-focus-zone="chat" data-context-menu-pane={conversationId} {...drop.handlers}>
      <ChatDropOverlay active={drop.active} />
      {!compact ? <ChatTabStrip
          tabs={chatTabs}
          activeTabId={conversationId}
          onActivate={host.select}
          onClose={(id) => { announce('polite', 'Conversation tab closed.'); runConversationAction(host.detach(id)); }}
          onNew={() => runConversationAction(host.create())}
          onDuplicate={(id) => runConversationAction(host.duplicate(id))}
          onMute={(id) => runConversationAction(host.mute(id))}
          onRepository={repository.open}
        /> : null}
      <DetachedDraftRecovery host={host} />
      <div className="layout__transcript">
        <TranscriptViewport key={`${conversationId ?? 'no-active-conversation'}:${history?.attachment.attachment_id ?? ''}`} positionKey={conversationId} olderHistory={olderHistory} revision={`${inbox.chips.map((chip) => `${chip.item.item_id}:${chip.item.state}:${chip.submitting}:${chip.retryable}:${chip.error}`).join(',')}:${transcriptContentRevision}:${compact ? controlPanels.inlineReview?.revision ?? '' : ''}:${workflowError ?? ''}:${pasteError ?? ''}:${linkError ?? ''}:${modelPicker.choiceError}:${effortMutation.error ?? ''}:${usage.stripProps.cacheSpike ?? ''}:${host.operations.map((operation) => `${operation.requestId}:${operation.state}`).join(',')}:${host.active?.liveOperations.map((operation) => operation.provider_wait?.until ?? '').join(',') ?? ''}:${host.images.map((item) => `${item.id}:${item.state}:${item.error ?? ''}`).join(',')}`}>
          <ChildResultLabelSource.Provider value={host.client.readChildResultLabel}>
          <Transcript emptyMessage={branchEmptyMessage(conversationId, host.catalog, chatTabs) ?? modelStep.emptyLine} pendingInbox={inbox} turnRoutes={turnRoutes} waitingReply={waitingReply} onOpenPolicyPark={controlPanels.onOpenPolicyPark} thinkingDefaultOpen={displayDefaults.showThinkingByDefault ?? true} messages={host.messages} assistantLabel={host.active?.coordinate.standing_agent_id} renderToolCall={renderToolCall} parentConversationId={conversationId} onOpenChildResult={childNavigation.handleOpenChildResult} onOpenLink={openTranscriptLink}
            onBranch={onBranch} localNotices={transcriptNotices} />
          </ChildResultLabelSource.Provider>
          {compact && controlPanels.inlineReview && <div className="layout__inlineReview">{controlPanels.inlineReview.content}</div>}
        </TranscriptViewport>
      </div>
      <ChatGoals active={activeGoal} onOpenRun={controlPanels.onOpenRun} client={host.client} coordinate={goalCoordinate} catalog={host.catalog} />
      <Composer
        key={conversationId ?? 'no-active-conversation'}
        onSend={onComposerSend}
        onStop={onComposerStop}
        besideSend={besideSend} fieldNote={fieldNote}
        inbox={inbox}
        modelLabel={modelChip}
        placeholder={`Message ${host.active?.coordinate.standing_agent_id.split(':')[1] || 'prime'}…`}
        effortLevel={effortLevel} effortOverride={effortOverride} effortSource={effortSource} effortOptions={effortOptions}
        onEffortChange={host.ready ? effortMutation.apply : undefined} effortBusy={effortMutation.busy} effortError={effortMutation.error}
        accessTier={accessTier} accessDefaultTier={defaultPermissionTier}
        onAccessTierChange={host.ready && host.activeId ? onComposerAccessChange : undefined}
        accessBusy={accessMutation.busy} accessError={accessMutation.error}
        noHost={host.hostState === 'no-host'}
        starting={host.ready?.chat_only === true}
        modelChoicePending={host.active !== null && !host.active.modelChoiceInitialized}
        selectedRouteModel={effectiveRouteChoice} preferredSelection={host.modelChoiceSource === 'agent_preference'} preferenceReason={modelPicker.preferenceReason} modelSelectionReady={modelPicker.selectedReady}
        onSetModelDefault={effectiveRouteChoice ? setModelDefault : undefined}
        onModelChange={modelPicker.choose} onModelPickerFocus={openModelPicker} modelStep={modelStep.step} modelMenuRequest={modelStep.openRequest} onSetUpAuto={modelPicker.autoNeedsSetup ? setUpAuto : undefined} modelOptions={modelPicker.options} manualRoutes={modelPicker.manualRoutes} onManualModelChoice={modelPicker.chooseManual} modelPickerBusy={modelPicker.busy} modelPickerLoading={modelPicker.loading} onOpenProviderAdmin={onComposerOpenAdmin} pickerPrefs={pickerPrefs}
        imageOutputNotice={imageNotice}
        defaultValue={host.active?.draft ?? ''}
        draftStore={host.draftStore?.(host.activeId ?? '')}
        onValueChange={host.setDraft}
        onFocusObservation={reportFocusObservation}
        imageImportAvailable={host.imageImportAvailable}
        imageInput={imageInput}
        images={host.images}
        onAttach={host.captureImageChooser}
        onImageFiles={host.addImageFiles}
        onImagePasteFeedback={onComposerImageFeedback}
        onRemoveImage={host.removeImage}
        renderUsageStrip={renderUsageStrip}
      />
    </div>
    </PlanSurfaceContext.Provider>
    </SurfaceErrorBoundary>
  );
}
