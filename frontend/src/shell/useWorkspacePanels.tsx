import { PaneRecoveryProvider } from './paneRecovery';
import { useBrowserPaneRecovery } from './useRemotePaneRecovery';
import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';
import { AdminView, type AdminSection } from '../admin/AdminView';
import { AlertNotificationBanner } from '../control-plane/AlertNotificationBanner';
import { useControlPlanePanels } from '../control-plane/ControlPlanePanels';
import type { useConversationControllers } from './useConversationControllers';
import type { useUsageDialog } from './useUsageDialog';
import type { StageTab } from './Stage';
import { useOnboardingState } from '../onboarding/useOnboardingState';
import { OnboardingStateRow } from '../onboarding/OnboardingStateRow';
import { stateFor } from '../state-vocab';
import { OnboardingWizard } from '../onboarding/OnboardingWizard';
import { useAlertNotifications } from '../control-plane/useAlertNotifications';
import { useAlertActivationRoute } from '../control-plane/useAlertActivationRoute';
import { alertDestination } from '../control-plane/alertDestination';
import type { AlertEvent } from '../bridge/generated/alerts.gen';
import type { AnnouncementLevel } from './useAnnouncer';
import { useTaskCompletionAnnouncements } from './useTaskCompletionAnnouncements';
import { useMemoryBankController } from '../admin/useMemoryBankController';
import { useMemorySemanticController } from '../admin/useMemorySemanticController';
import { useMemoryIndexController } from '../admin/useMemoryIndexController';
import { useMemoryGraphMutationController } from '../admin/useMemoryGraphMutationController';

interface WorkspacePanelsOptions {
  readonly displayControls?: ReactNode;
  readonly announce: (level: AnnouncementLevel, message: string) => void;
  readonly host: ReturnType<typeof useConversationControllers>;
  readonly usage: ReturnType<typeof useUsageDialog>;
  readonly enabled: boolean;
  readonly activeSurface: string;
  readonly onSelectSurface: (tab: StageTab) => void;
  readonly onOpenConversation: (id: string) => Promise<void>;
  readonly onOpenChat: () => void;
  readonly onProbeBoard: () => void;
}

/** Shared observations and exact navigation outlive individual stage panels. */
export function useWorkspacePanels({ host, usage, enabled, activeSurface, onSelectSurface,
  onOpenConversation, onOpenChat, onProbeBoard, announce, displayControls }: WorkspacePanelsOptions) {
  const recovery = useBrowserPaneRecovery();
  const [adminSection, setAdminSection] = useState<AdminSection>('general');
  // Admin unmounts when another stage or section opens; its Runs disclosures keep their open state here so a return shows them as left.
  const [adminHoldsOpen, setAdminHoldsOpen] = useState(false);
  const [adminJobRunsOpen, setAdminJobRunsOpen] = useState(false);
  const [policyParkFocusId, setPolicyParkFocusId] = useState<string | undefined>();
  // The agent an alert's schedule belongs to, until the Agents section has shown it.
  const [agentFocus, setAgentFocus] = useState<string | undefined>();
  const onAgentFocused = useCallback(() => setAgentFocus(undefined), []);
  const selectSurfaceRef = useRef(onSelectSurface); selectSurfaceRef.current = onSelectSurface;
  const memoryBank = useMemoryBankController(host.client, activeSurface === 'admin' && adminSection === 'memory' && Boolean(host.ready));
  const memorySemantic = useMemorySemanticController(host.client, memoryBank, activeSurface === 'admin' && adminSection === 'memory' && Boolean(host.ready));
  const memoryIndex = useMemoryIndexController(host.client, memoryBank, activeSurface === 'admin' && adminSection === 'memory' && Boolean(host.ready));
  const memoryGraph = useMemoryGraphMutationController(host.client, memoryBank, activeSurface === 'admin' && adminSection === 'memory' && Boolean(host.ready));
  const setup = useOnboardingState(host.client, Boolean(host.ready));
 useEffect(() => { if (setup.error) announce('polite', setup.error); }, [setup.error, announce]);
 useEffect(() => { if (setup.accessibility.error) announce('polite', setup.accessibility.error); }, [setup.accessibility.error, announce]);
 useEffect(() => { if (setup.modelDefault.error) announce('polite', setup.modelDefault.error); }, [setup.modelDefault.error, announce]);
  const alerts = useAlertNotifications(host.client, Boolean(host.ready) && setup.phase !== 'setup', announce);
  useTaskCompletionAnnouncements(host.client, Boolean(host.ready) && setup.phase !== 'setup');
  const onOpenAdmin = (section: AdminSection) => {
    setAdminSection(section); onSelectSurface('admin');
    requestAnimationFrame(() => (document.getElementById(`admin-section-${section}`) ?? document.getElementById(`admin-${section}-heading`))?.focus());
  };
  const openSetupRef = useRef(setup.open); openSetupRef.current = setup.open;
  const openSetup = useCallback(() => openSetupRef.current(), []);
  const leaveSetup = async (result: 'skipped' | 'completed') => {
    setup.finish(result); onOpenChat();
    // Refresh is useful observation; it cannot veto the explicit session exit.
    void Promise.allSettled([host.providerTopology.refresh(), host.refreshChatModels()]);
  };
  const adminReadsRuns = activeSurface === 'admin' && adminSection === 'runs' && Boolean(host.ready);
  const panels = useControlPlanePanels(host.client, (enabled || activeSurface === 'chat' || adminReadsRuns) && setup.phase !== 'setup', Boolean(host.ready), onOpenConversation,
    onSelectSurface, activeSurface, host.selectedRouteModel, onOpenChat, policyParkFocusId,
    { operations: host.counts?.operations, catalog: host.catalog, spendToday: usage.stripProps.todayCost, runningCount: host.counts?.running,
      waitingCount: alerts.stale || alerts.view?.badge.observed !== true ? undefined : alerts.view.badge.waiting_count }, activeSurface === 'admin' && adminSection === 'runs');
  const onOpenPolicyPark = useCallback((parkId: string) => {
    setPolicyParkFocusId(undefined);
    requestAnimationFrame(() => setPolicyParkFocusId(parkId));
    selectSurfaceRef.current('board');
  }, []);
  // Navigates by alertDestination, the same answer the Alerts list labels its button with.
  const onOpenAlertEvent = (event: AlertEvent) => {
    const destination = alertDestination(event);
    if (destination === 'policy_park' && event.policy_park_id) { onOpenPolicyPark(event.policy_park_id); return; }
    if (destination === 'hold' || destination === 'run') { panels.onOpenAlertRun(event); return; }
    if (destination === 'conversation' && event.conversation_id) { void onOpenConversation(event.conversation_id); return; }
    if (destination === 'schedule' && event.standing_agent_id) { setAgentFocus(event.standing_agent_id); onOpenAdmin('agents'); return; }
    onOpenAdmin('alerts');
    requestAnimationFrame(() => { const target = document.getElementById(destination === 'ceilings' ? 'alerts-ceilings-heading-table' : 'alert-activity-heading'); target?.focus({ preventScroll: true }); target?.scrollIntoView({ block: 'start' }); });
  };
  // A clicked OS notification arrives on the alerts projection the host already
  // publishes. An exact event opens through the same navigation as the in-app
  // Open control; a settled or replaced target returns its state instead, and the
  // Alerts surface shows that rather than a stale destination.
  const alertActivation = useAlertActivationRoute(alerts.view, onOpenAlertEvent, announce);
  const admin = <><AdminView displayControls={displayControls} client={host.client} memoryBank={memoryBank} memorySemantic={memorySemantic} memoryIndex={memoryIndex} memoryGraph={memoryGraph} alerts={alerts} alertActivation={alertActivation} onOpenAlertEvent={onOpenAlertEvent} topology={host.providerTopology} ready={host.activeReady}
    commandJobs={panels.commandJobs} runListObservation={panels.runListObservation} teamsChannels={panels.teamsChannels} selectedRunId={panels.selectedRunId} onSelectRun={panels.onSelectRun}
    holdsOpen={adminHoldsOpen} onHoldsOpenChange={setAdminHoldsOpen} jobRunsOpen={adminJobRunsOpen} onJobRunsOpenChange={setAdminJobRunsOpen}
    agentFocus={agentFocus} onAgentFocused={onAgentFocused} section={adminSection} onSectionChange={setAdminSection} operations={host.operations}
    selectedRouteModel={host.selectedRouteModel} conversationId={host.activeId ?? undefined} bindings={host.bindings} conversationArchive={host.archive}
    onOpenUsage={usage.open} onOpenSetup={setup.open} onOpenBrowser={() => onSelectSurface('browser')} onProbeBoard={onProbeBoard} onResumeConversation={onOpenConversation}
    onNewAgentConversation={async (definition) => { await host.createForAgent(definition); onOpenChat(); }} />
 {setup.error && <OnboardingStateRow state={stateFor('failed')} line={setup.error} live="alert" retry={{ run: setup.retry }} />}
 {setup.accessibility.error && <OnboardingStateRow state={stateFor('failed')} line={setup.accessibility.error} live="alert" retry={{ run: setup.accessibility.read }} />}
 {setup.modelDefault.error && <OnboardingStateRow state={stateFor('failed')} line={setup.modelDefault.error} live="alert" retry={{ run: setup.modelDefault.read }} />} </>;
  const onboarding = setup.phase === 'setup' ? <><OnboardingWizard client={host.client}
    topology={host.providerTopology} ready={host.activeReady} accessibility={setup.accessibility} modelDefault={setup.modelDefault}
    firstRun={{ inProgress: setup.preference === 'in_progress', unmarked: setup.unmarked }}
    onSkip={() => void leaveSetup('skipped')} onOpenGormlin={() => leaveSetup('completed')} />
    {setup.error && <OnboardingStateRow state={stateFor('failed')} line={setup.error} live="alert" retry={{ run: setup.retry }} />} </> : null;
  // The alert notice moved off the chat stage to the top of the Board; a hold alert would only repeat the holds inbox beneath it.
  const alertBanner = <AlertNotificationBanner notice={panels.rulingBannerState.count > 0 && alerts.notice?.event.event_kind === 'dag:task_holding' ? null : alerts.notice} onOpen={onOpenAlertEvent} onDismiss={alerts.dismiss} />;
  return { ...panels, board: <>{alertBanner}{panels.board}</>, inlineReview: panels.inlineReview?.conversationId === host.activeId ? panels.inlineReview : null,
	admin: recovery ? <PaneRecoveryProvider scope={recovery.adminScope} required={recovery.adminRequired}>{admin}</PaneRecoveryProvider> : admin, alerts, onOpenAlertEvent, onOpenPolicyPark, onOpenAdmin, openSetup, onboarding, onboardingActive: setup.phase === 'setup' };
}
