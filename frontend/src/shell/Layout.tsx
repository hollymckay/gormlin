import { useLayoutToolCalls } from './useLayoutToolCalls';
import { browserRuntime, isBrowserView, registerBrowserRecovery } from '../bridge/browserRuntime';
import { RemotePaneRecoveryProvider, useBrowserPaneRecovery } from './useRemotePaneRecovery';
import { AskUserDialog } from './AskUserDialog'; import { WebMCPConsentDialog } from './WebMCPConsentDialog';
import { WebMCPInteractionNotice } from './WebMCPInteractionNotice';
import { useExternalOpenReveal } from './useExternalOpenReveal';
import { WebMCPContext, useWebMCPState } from '../browser/useWebMCPState';
import { useTranscriptLinks } from './useTranscriptLinks';
import { useLocalFiles } from './useLocalFiles'; import { LocalFileContext } from './LocalFileAnchor'; import { DocumentView } from '../help/DocumentView';
import { transcriptRevision } from './layoutTranscriptPresentation';
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import './Layout.css';
import './focus-zones.css';
import { Titlebar } from './Titlebar'; import { TopBar } from './TopBar'; import { LiveCluster } from './LiveCluster'; import { RemoteConnectionStatus } from './RemoteConnectionStatus';
import { useRecentProblems } from '../diagnostics/useRecentProblems';
import { RendererRecoveryNotice } from './RendererRecoveryNotice';
import { ChatSurface } from './ChatSurface';
import { Stage } from './Stage';
import { SkipLinks, focusSkipTarget } from './SkipLinks';
import { Announcer } from './Announcer'; import { SplitView } from '../primitives/splitview';
import { useAnnouncer } from './useAnnouncer';
import { useFocusZones } from './useFocusZones';
import { useShellKeyboard } from './useShellKeyboard';
import { useShellNavigation } from './useShellNavigation';
import { useShellState } from './useShellState';
import { useShellMode } from './useShellMode';
import { useConversationControllers } from './useConversationControllers';
import { composerChipState } from './composerChipState';
import { imageInputSupport, routeServesOtherMakersModels } from '../bridge/modelCapabilities';
import { useComposerEffortEvent } from './useComposerEffortEvent';
import { useEffortChipMutation } from './useEffortChipMutation';
import { useBrowserDriving } from './useBrowserDriving';
import { useBrowserControl } from '../browser/browserControl';
import { useBrowserAnswerBridge } from '../browser/useBrowserAnswer';
import { typedErrorOf } from './transcriptModel';
import { useWorkspacePanels } from './useWorkspacePanels';
import { useChildResultNavigation } from './useChildResultNavigation';
import { UsageDiagnosticModal } from '../usage/UsageDiagnosticModal';
import { useUsageDialog } from './useUsageDialog';
import { ConversationWorkflowControls, type ConversationWorkflowControlsHandle } from './ConversationWorkflowControls';
import { ShellLayoutControls } from './ShellLayoutControls';
import { useConversationWorkspaceDialog } from './useConversationWorkspaceDialog';
import { ConfigFileNotice } from './ConfigFileNotice';
import { ShellClipboardEffect } from './ShellClipboardEffect';
import { useComposerModelPicker } from './useComposerModelPicker';
import { AUTO_LABEL } from './useAutoRouteOptions';
import { AUTO_POOL_ID } from '../bridge/routeModelChoiceClient';
import { useShellZoom } from './useShellZoom'; import { useShellPointerClaim } from './useShellPointerClaim';
import { useTextSizing } from './textPreferences';
import './textSizing.css';
import { useContextStatusPanel } from './ContextStatusPanel';
import { NativeCatalogRefresh } from './NativeCatalogRefresh';
import { GoalsPanel } from '../goals/GoalsPanel'; import { QuickActions } from './QuickActions';
import { HelpView } from '../help/HelpView';
import { useQuickActions } from './useQuickActions';
import { useShellContextMenu } from './useShellContextMenu';
import { ContextWindowChoice } from '../usage/ContextWindowChoice';
import { windowChoiceAnnouncement, windowChoiceOptions } from '../usage/contextWindowChoiceText';
import { useWindowChoiceMutation } from './useWindowChoiceMutation';
import { sendAgain, type SendAgainActionRequest } from './messageActions';
import { useBoardPanes } from './useBoardPanes';
import { useArtifactSurfaceOwner } from '../artifacts/useArtifactSurfaceOwner';
import { ArtifactSurfaceContext } from '../artifacts/artifactSurface';
import { ArtifactsStage } from '../artifacts/ArtifactsStage';
import { BoardPanesProvider } from './BoardPaneDragLayer';
import { useBackgroundCalls } from './useBackgroundCalls'; import { BackgroundCallsContext } from './backgroundCallsContext'; import { JobNoticeSource } from './jobNotice';
function LayoutContent() {
  const remoteRecovery = useBrowserPaneRecovery();
  const shell = useShellState();
  useTextSizing();
  const { announce } = useAnnouncer();
  const browser = useBrowserControl();
  const host = useConversationControllers({ announce, browser: browser.state,
    managedRecovery: isBrowserView(), recoveryViews: remoteRecovery?.views });
  const refreshViews = useRef(host.refreshViews);
  refreshViews.current = host.refreshViews;
  useEffect(() => {
    if (!isBrowserView()) return;
    return registerBrowserRecovery((epoch, context) => refreshViews.current(epoch, context));
  }, []);
  useShellZoom(host.client, host.ready, announce);
  useShellPointerClaim(host.client, host.ready);
  const webmcp = useWebMCPState(host.client, Boolean(host.ready));
  const modelPicker = useComposerModelPicker(host.client, host.providerTopology, host.providerTopology.refresh, host.selectedRouteModel, host.selectRouteModel, host.activeId, host.active?.coordinate.standing_agent_id ?? null, false);
  const effectiveRouteChoice = host.selectedRouteModel;
  // Usage may use newer evidence for the same exact semantic choice; this
  // projection never writes back to the persisted composer selection.
  const usageRouteChoice = modelPicker.usageRouteChoice ?? effectiveRouteChoice;
  const repository = useConversationWorkspaceDialog(host);
  const [workflowError, setWorkflowError] = useState<string | null>(null); const [pasteError, setPasteError] = useState<string | null>(null);
  // A link or file that could not be opened is its own notice: refreshing saved state does nothing for it.
  const [linkError, setLinkError] = useState<string | null>(null);
  useEffect(() => { setWorkflowError(null); setPasteError(null); setLinkError(null); }, [host.activeId]);
  const announceRef = useRef(announce); announceRef.current = announce;
  const runConversationAction = useCallback((action: Promise<unknown>) => {
    setWorkflowError(null);
    void action.catch((error) => {
      const typed = typedErrorOf(error);
      // The sentence is shown; the error code stays out of the visible notice.
      const text = typed ? typed.message : 'Conversation action could not be completed.';
      setWorkflowError(text); announceRef.current('assertive', text);
    });
  }, []);
  const usage = useUsageDialog({ shell, client: host.ready ? host.client : undefined,
    policyClient: host.ready ? host.client : undefined,
    selectedRouteModel: usageRouteChoice ?? undefined, topology: host.providerTopology, conversationId: host.active?.coordinate.conversation_id,
    emptyConversationHydrated: host.active?.hydrated === true && host.active.messages.length === 0,
    operationsRevision: host.operations.map((op) => `${op.requestId}:${op.operationId}:${op.state}`).join('|'),
    activeOperations: host.counts?.running });
  const conversationTitles = useMemo(() => new Map(host.catalog.map((entry) => [entry.conversation_id, entry.title])), [host.catalog]);
  const contextPanel = useContextStatusPanel({ client: host.client, conversation: host.active,
    onSendIntent: (text) => host.send(text, false), onOpenConversation: host.resume,
    nativeToolRefresh: <NativeCatalogRefresh client={host.client} ready={host.activeReady} selectedRouteModel={effectiveRouteChoice} operations={host.operations} /> });
  const windowMeasurement = usage.ambientTodayReply?.context_window;
  const windowMeasurementHere = windowMeasurement?.conversation_id === undefined || windowMeasurement.conversation_id === host.activeId ? windowMeasurement : undefined;
  const windowMutation = useWindowChoiceMutation(host.setConversationWindow, host.activeId ?? '',
    (value) => windowChoiceAnnouncement(value, windowChoiceOptions(windowMeasurementHere) ?? []), announce);
  const driving = useBrowserDriving(browser.state.input_owner, browser, () => announce('assertive', 'Agent stopped'));
  const responsive = useShellMode({ announce: (message) => announce('polite', message) });
  const compact = isBrowserView() || responsive.mode === 'compact';
  // The compact shell defaults to Compact density; an explicit saved choice wins.
  const density = shell.densityOverride ?? (compact ? 'compact' : 'aaa');
  const focusRef = useRef<ReturnType<typeof useFocusZones> | null>(null);
  const focusProxy = {
    get activeZone() { return focusRef.current?.activeZone ?? 'topbar'; },
    focusZone: (zone: 'topbar' | 'chat' | 'stage') => focusRef.current?.focusZone(zone) ?? false,
  };
  const navigation = useShellNavigation({ setStageTab: shell.setStageTab, announce, compact,
    focus: focusProxy, resume: host.resume });
  const { compactChat, setCompactChat, chatCollapsed, openStage, openChat, openConversation, collapseChat } = navigation;
  useLayoutEffect(() => { remoteRecovery?.setActiveSurface(compactChat ? 'chat' : shell.stageTab); },
    [remoteRecovery, compactChat, shell.stageTab]);
  const background = useBackgroundCalls({ client: host.client, conversations: host.conversations, activeId: host.activeId, announce, openJobs: () => openStage('jobs') });
  useExternalOpenReveal(browser, openStage);
  const [boardProbeGeneration, setBoardProbeGeneration] = useState(0);
  const conversationPickerRef = useRef<ConversationWorkflowControlsHandle | null>(null);
  const focus = useFocusZones({
    announce: (message) => announce('polite', message),
    revealZone: navigation.revealZone,
  });
  focusRef.current = focus;
  const browserAnswer = useBrowserAnswerBridge({ activeId: host.activeId, conversations: host.browserConversations,
    loadConversation: host.loadBrowserConversation, send: host.sendBrowserAsk, browser,
    sendPreparedAnswer: host.sendPreparedBrowserAnswer, openConversation, onPrimeObserved: host.reconcileBrowserAnswerPrime });
  const openTranscriptLink = useTranscriptLinks({ browser, openBrowser: () => openStage('browser'),
    selectPage: () => browserAnswer.answer?.onSelectAnswer(''), reportError: setLinkError, announce });
  // Local file links in chat, Board panes and documents: shown in the app where it can, else the editor.
  const localFiles = useLocalFiles({ client: host.client, openLink: openTranscriptLink, showDocument: () => openStage('document'), reportError: setLinkError, announce });
  useShellContextMenu(host.client, { openLink: openTranscriptLink, send: (text, interrupt, conversationId) => host.send(text, interrupt, undefined, conversationId) });
  const controlPanels = useWorkspacePanels({ host, usage, announce, displayControls: <ShellLayoutControls density={density} panePosition={shell.panePosition} onDensity={shell.setDensityOverride} onPanePosition={shell.setPanePosition} />, enabled: Boolean(host.ready) && !(compact && compactChat)
    && ['board', 'jobs', 'teams'].includes(shell.stageTab), activeSurface: compact && compactChat ? 'chat' : shell.stageTab,
    onOpenConversation: openConversation, onSelectSurface: openStage, onOpenChat: openChat,
    onProbeBoard: () => { openStage('board'); setBoardProbeGeneration((generation) => generation + 1); } });
  const childNavigation = useChildResultNavigation(host.client, host.activeId ?? '', openConversation);
  // The Admin rail badge and this top-bar chip read the same seen cursor.
  const hostProblems = useRecentProblems(host.client, false);
  const [quickActionsOpen, setQuickActionsOpen] = useState(false);
  useShellKeyboard({ enabled: !controlPanels.onboardingActive, announce, driving, browser, focus, navigation, usage,
    conversationPickerRef, usageModalOpen: shell.usageModalOpen, openQuickActions: () => setQuickActionsOpen(true), openHelp: () => openStage('help'), runInBackground: background.fromKeyboard });
  // The macOS Help menu runs this event in the shell page (shim_mac_help_darwin.m).
  useEffect(() => {
    const open = (): void => openStage('help');
    window.addEventListener('gormlin:open-help', open);
    return () => window.removeEventListener('gormlin:open-help', open);
  }, [openStage]);
  const quickActions = useQuickActions({ openStage, usage, conversationPickerRef, newConversation: () => runConversationAction(host.create()), driving });
  useEffect(() => {
    if (typeof window === 'undefined') return;
    const params = new URLSearchParams(window.location.search);
    if (params.get('autorun') === '1') {
      openStage('admin');
    }
    if (params.get('autorun_stage') === 'browser') {
      openStage('browser');
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  const sendAgainFromFailure = useCallback((request: SendAgainActionRequest) => {
    const { text, ...receipt } = request;
    return sendAgain(text, host.send, receipt);
  }, [host.send]);
  const renderToolCall = useLayoutToolCalls(host.selectedRouteModel !== null, sendAgainFromFailure);
  const boardPanes = useBoardPanes({ host, compact, stageTab: shell.stageTab, openStage, announce, renderToolCall, openLink: openTranscriptLink, modelOptions: modelPicker.options });
  // One client and one selection for the chat's artifact cards, the Artifacts tab and the Board's review slot.
  const artifactSurface = useArtifactSurfaceOwner({ requests: host.client, activeId: host.activeId ?? undefined, messages: host.messages,
    stageTab: shell.stageTab, chatShown: compact && compactChat, openStage });
  const selectedModel = modelPicker.options.find((option) => option.routeModel && effectiveRouteChoice
    && (option.routeModel.pool_id ?? '') === (effectiveRouteChoice.pool_id ?? '')
    && option.routeModel.account_id === effectiveRouteChoice.account_id
    && option.routeModel.route_instance_id === effectiveRouteChoice.route_instance_id
    && option.routeModel.vendor_model_id === effectiveRouteChoice.vendor_model_id
    && option.routeModel.execution_mode === effectiveRouteChoice.execution_mode);
  const modelChip = effectiveRouteChoice?.pool_id === AUTO_POOL_ID ? AUTO_LABEL : effectiveRouteChoice?.pool_id ? selectedModel ? `Pool · ${selectedModel.label}` : 'Pool'
    : effectiveRouteChoice?.vendor_model_id ?? 'Choose model';
  const { effortLevel, effortOverride, effortSource, effortOptions, thinking, effort, accessTier } = composerChipState(
    host.active?.modelChoiceEffort ?? null, host.active?.modelChoiceEffortOverride ?? '',
    host.active?.modelChoiceEffortSource ?? 'admin', effectiveRouteChoice, selectedModel?.capabilities,
    selectedModel !== undefined && !selectedModel.key.startsWith('saved:') && !selectedModel.routeModel?.explicit_unverified,
    { value: host.active?.modelChoiceInheritedEffort ?? '', source: host.active?.modelChoiceInheritedSource ?? 'admin' }, host.permissionTier, selectedModel?.poolEffort);
  useComposerEffortEvent(host.client, modelPicker.debug, modelChip, thinking, effort);
  const imageInput = effectiveRouteChoice
    ? { support: imageInputSupport(selectedModel?.capabilities), model: effectiveRouteChoice.vendor_model_id,
      hostsOtherMakers: routeServesOtherMakersModels(effectiveRouteChoice.route_type_id) } : undefined;
  const effortMutation = useEffortChipMutation(host.setConversationEffort, host.activeId ?? '', announce);
  const transcriptContentRevision = useMemo(() => transcriptRevision(host.messages), [host.messages]);
  const chatSurface = <ChatSurface {...{
    compact, host, runConversationAction, repository, workflowError, linkError, pasteError, setPasteError, announce,
    modelPicker, usage, effortMutation, controlPanels, childNavigation,
    transcriptContentRevision, renderToolCall, openTranscriptLink, effectiveRouteChoice,
    modelChip, effortLevel, effortOverride, effortSource, effortOptions, accessTier, defaultPermissionTier: host.defaultPermissionTier, openStage, openConversation,
    imageInput,
  }} />;
  if (controlPanels.onboardingActive) return <div className="layout layout--onboarding" data-shell-mode="onboarding" data-density="aaa"><Announcer key="announcer" />{!isBrowserView() && <Titlebar key="titlebar" firstRun />}<ShellClipboardEffect client={host.client} />{isBrowserView() && <RemoteConnectionStatus />}{controlPanels.onboarding}</div>;
  const stage = (
    <Stage
      stageTab={shell.stageTab} onSelect={openStage} density={density}
      chatTab={compact ? { selected: compactChat, onSelect: openChat, surface: chatSurface } : undefined}
      banner={<><ShellClipboardEffect client={host.client} /><ConfigFileNotice client={host.client} /></>}
      onTabBarNaturalWidth={responsive.reportTabBarWidth}
      boardBadge={controlPanels.alerts.stale ? undefined : controlPanels.alerts.view?.badge}
      browser={browser}
	      toolbar={shell.stageTab === 'board' && !(compact && compactChat) ? <>{controlPanels.boardLayoutControl}</> : undefined}
      browserAsk={browserAnswer.onAsk} browserAnswer={browserAnswer.answer}
      browserAskTargets={browserAnswer.askTargets}
      browserAskTargetId={browserAnswer.askTargetId}
      jobs={controlPanels.jobs} board={controlPanels.board} teams={controlPanels.teams}
      artifacts={<ArtifactsStage />} artifactsBadge={artifactSurface.badge}
      help={<HelpView onOpenLink={openTranscriptLink} />}
      openDocument={localFiles.document === null ? null : { name: localFiles.documentName, view: <DocumentView client={host.client} target={localFiles.document} canGoBack={localFiles.canGoBack} onBack={localFiles.back} onOpenLink={openTranscriptLink} /> }}
      boardProbeGeneration={boardProbeGeneration}
    >
      {controlPanels.admin}
    </Stage>
  ); return (
    <WebMCPContext.Provider value={webmcp}><ArtifactSurfaceContext.Provider value={artifactSurface.value}><BackgroundCallsContext.Provider value={background}><JobNoticeSource.Provider value={host.client}><LocalFileContext.Provider value={localFiles.actions}><BoardPanesProvider value={boardPanes.context} store={boardPanes.store}>
    <div
      className="layout"
      data-shell-mode={compact ? 'compact' : responsive.mode}
      data-density={density}
      // Receipt for DOM inspection: the derived collapse threshold in px.
      data-shell-viability-width={responsive.viabilityWidth}
    >
      <SkipLinks
        onSkipChat={() => { openChat(); requestAnimationFrame(() => focus.focusZone('chat')); }}
        onSkipStage={() => { openStage(shell.stageTab); requestAnimationFrame(() => focusSkipTarget('[data-stage-content]')); }}
      />
      <Announcer key="announcer" />{isBrowserView() && <RemoteConnectionStatus />}
      <AskUserDialog client={host.client} enabled={Boolean(host.ready)} onOpenLink={openTranscriptLink} />
      <WebMCPConsentDialog />
      <QuickActions open={quickActionsOpen} onClose={() => setQuickActionsOpen(false)} actions={quickActions} />
      {usage.modalProps ? <UsageDiagnosticModal {...usage.modalProps} conversationTitles={conversationTitles} density={density} contextTools={<><ContextWindowChoice measurement={windowMeasurementHere} choice={host.modelChoiceWindow}
        busy={windowMutation.busy} disabled={!host.ready || host.active?.attachment == null} error={windowMutation.error} onChange={windowMutation.apply} />{contextPanel}</>} /> : null}
      {repository.dialog}
      {!isBrowserView() && <Titlebar key="titlebar" />}
      <RendererRecoveryNotice client={host.client} />
      <WebMCPInteractionNotice onShowBrowser={() => openStage('browser')} />
      <TopBar
        conversationCount={host.conversationCount}
        liveCluster={<LiveCluster counts={host.counts} waiting={controlPanels.alerts.view?.badge.observed !== true ? undefined : controlPanels.alerts.view.badge.waiting_count}
          ceilingStopped={controlPanels.alerts.view?.badge.observed === true && controlPanels.alerts.view.badge.ceiling_stopped} onOpenBoard={() => openStage('board')} onOpenDiagnostics={() => controlPanels.onOpenAdmin('diagnostics')}
          problems={hostProblems.reply === null ? null : { errors: hostProblems.unseen }} />}
        conversationPicker={<ConversationWorkflowControls ref={conversationPickerRef}
          catalog={host.catalog}
          activeId={host.activeId}
          onResume={(id) => runConversationAction(host.resume(id))}
          onRename={(id, title) => host.rename(id, title).then(() => announce('polite', 'Conversation renamed.'))}
          onNew={() => runConversationAction(host.create())}
          onPromote={() => runConversationAction(host.promote())}
          onRepository={repository.open}
          archive={host.archive}
          dispatches={host.active?.dispatches}
        />}
        onSearch={() => conversationPickerRef.current?.openSearch()}
        onHelp={() => openStage('help')} goals={<GoalsPanel client={host.client} coordinate={host.active?.coordinate ?? null} enabled={Boolean(host.ready)} accountingReady={!!host.ready && !host.ready.chat_only} catalog={host.catalog} />}
      />
      <div className="layout__body" ref={responsive.bodyRef}>
        {compact ? stage : (
          <SplitView
            chat={chatSurface} stage={stage}
            chatCollapsed={chatCollapsed}
            className={chatCollapsed ? 'split-view--chat-collapsed' : undefined}
            splitPercent={shell.chatSplit}
            onSplitChange={shell.setChatSplit}
            chatOnRight={shell.panePosition === 'right'}
            stageMinWidth={responsive.stageMinWidth} chatLabel="Chat"
            stageLabel="Stage"
          />
        )}
      </div>
    </div>
    </BoardPanesProvider></LocalFileContext.Provider></JobNoticeSource.Provider></BackgroundCallsContext.Provider></ArtifactSurfaceContext.Provider></WebMCPContext.Provider>
  );
}
export function Layout() {
  const runtime = browserRuntime();
  return runtime ? <RemotePaneRecoveryProvider readyForEpoch={runtime.readyForEpoch}><LayoutContent /></RemotePaneRecoveryProvider>
    : <LayoutContent />;
}
export default Layout;
