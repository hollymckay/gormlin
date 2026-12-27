import { useCallback, useEffect, useMemo, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import type { AlertEvent } from '../bridge/generated/alerts.gen';
import type { ActiveWorkItem } from '../bridge/generated/globalWork.gen';
import type { ConversationCatalogEntry } from '../bridge/generated/conversation.gen';
import { useJobsPanel } from '../jobs/JobsPanel';
import { useControlPlane } from './useControlPlane';
import { ControlPlaneStatus, ControlPlaneObservation, ControlPlaneObservationBody } from './ControlPlaneStatus';
import { BoardSurface } from './BoardSurface';
import { DAGJobsSurface } from './DAGJobsSurface';
import { DAGJobsRunEvidence, DAGJobsRunWork } from './DAGJobsRunEvidence';
import { useDAGJobsArtifacts } from './useDAGJobsArtifacts';
import { useDAGJobsReviews } from './useDAGJobsReviews';
import { useDAGJobsRunListObservation } from './useDAGJobsRunListObservation';
import { TeamsSurface } from './TeamsSurface';
import { useDAGTaskActions } from './useDAGTaskActions';
import { RulingBanner } from './RulingBanner';
import { useRulingBanner } from './useRulingBanner';
import { useTeamsWhenReleased } from './useTeamsWhenReleased';
import { useTeamsChannelsController } from './useTeamsChannelsController';
import { TeamsChannelsPage } from '../admin/TeamsChannelsPage';
import type { HoldTarget } from './useControlPlane';
import { namesHold } from './alertDestination';
import { useReviewPane } from '../review/useReviewPane';
import { offeredChangesetIds } from '../review/offeredChangesets';
import { withObservedReviewStates } from '../review/reviewSelection';
import { ReviewPane } from '../review/ReviewPane';
import { BoardReviewSlot } from '../review/BoardReviewSlot';
import { BoardReviewLayout, ReviewLayoutControl, type ReviewLayout } from '../review/BoardReviewLayout';
import { showBoardPaneOwnContent } from '../shell/boardPaneContext';
import { useBoardLaneDismissal } from './useBoardLaneDismissal';
import { readShellLayout, saveShellLayout } from '../shell/shellLayoutPreferences';
import { WorkerRoster } from './WorkerRoster';
import { TEAMS_UI_RELEASED } from '../shell/releaseFeatures';

/** One shell-owned controller survives every surface switch. */
export function useControlPlanePanels(client: HostClient, enabled: boolean, ready: boolean,
  onOpenConversation: (id: string) => Promise<void>, onSelectSurface: (tab: 'board' | 'jobs' | 'teams') => void, activeSurface: string,
  selectedRouteModel?: RouteModelChoice | null, onOpenChat?: () => void, policyParkFocusId?: string,
  boardWork?: { readonly operations?: readonly ActiveWorkItem[]; readonly catalog?: readonly ConversationCatalogEntry[]; readonly spendToday?: string | number; readonly waitingCount?: number; readonly runningCount?: number }, commandJobsVisible = false) {
  const plane = useControlPlane(client, enabled && ready, activeSurface === 'board' || activeSurface === 'jobs', activeSurface === 'jobs');
  const runList = useDAGJobsRunListObservation(plane);
  const boardPlane = plane.stageJobs ? { ...plane, snapshot: plane.boardSnapshot } : plane;
  const dismissal = useBoardLaneDismissal(client, plane);
  // The shell owns the command reader and the Jobs/Board inspection controllers
  // so navigation and disclosure switches cannot strand an exact action.
  const taskActions = useDAGTaskActions(client, plane.refresh);
  const commandJobs = useJobsPanel(client, commandJobsVisible);
  const onOpenJobs = () => { onSelectSurface('jobs'); };
  const onOpenBoard = () => { onSelectSurface('board'); };
  const onOpenRun = useCallback((runId: string) => { plane.selectRun(runId); onSelectSurface('jobs'); }, [onSelectSurface, plane.selectRun]);
  const onNavigateToHold = useCallback((target: HoldTarget) => {
    plane.selectHold(target); showBoardPaneOwnContent('board'); onSelectSurface('board');
  }, [onSelectSurface, plane.selectHold]);
  const onOpenAlertRun = useCallback((event: AlertEvent): boolean => {
    if (!event.run_id) return false;
    if (namesHold(event)) {
      onNavigateToHold({ runId: event.run_id, taskId: event.task_id, attemptId: event.attempt_id,
        holdId: event.hold_id, generation: event.hold_generation, nonce: crypto.randomUUID() });
    } else {
      plane.selectRun(event.run_id);
      if (event.task_id) plane.selectTask(event.task_id);
      onSelectSurface('jobs');
      requestAnimationFrame(() => document.querySelector<HTMLElement>('[data-stage-content]')?.focus());
    }
    return true;
  }, [onNavigateToHold, onSelectSurface, plane.selectRun, plane.selectTask]);
  const rulingBanner = useRulingBanner(client, ready, onNavigateToHold);
  const teamsActive = TEAMS_UI_RELEASED && activeSurface === 'teams';
  const teamsController = useTeamsWhenReleased(client, enabled && TEAMS_UI_RELEASED, teamsActive);
  const teamsChannels = useTeamsChannelsController(client);
  useEffect(() => { if (TEAMS_UI_RELEASED && teamsActive && enabled && ready) void teamsChannels.refreshAll(); }, [teamsActive, enabled, ready, teamsChannels.refreshAll]);
  const onOpenTeamChannel = useCallback((channelId: string) => { teamsController.onTeamsSelectChannel('team', '', channelId); onSelectSurface('teams'); }, [onSelectSurface, teamsController.onTeamsSelectChannel]);
  const teamsChannelsPage = <TeamsChannelsPage controller={teamsChannels} directory={teamsController.projection?.directory.members ?? []} onOpenTeamChannel={onOpenTeamChannel} onRefreshDirectory={teamsController.refreshDirectory} />;
  // Chat stays visible beside a selected stage surface in the expanded layout.
  const teamsWorkerRoster = TEAMS_UI_RELEASED ? <WorkerRoster client={client} enabled={enabled && teamsActive} onOpenConversation={onOpenConversation} /> : null;
  const selectedRun = plane.snapshot?.run?.run_id === plane.selectedRunId ? plane.snapshot.run : undefined;
  const offeredChangesets = useMemo(() => offeredChangesetIds(selectedRun), [selectedRun]);
  const pane = useReviewPane(client, enabled && ready, plane.selectedRunId, offeredChangesets, activeSurface === 'board', () => showReviewPane());
  const review = pane.review;
  const [initialLayout] = useState(readShellLayout);
  const [reviewLayout, setReviewLayout] = useState<ReviewLayout>(initialLayout.reviewLayout);
  useEffect(() => { saveShellLayout({ ...readShellLayout(), reviewLayout }); }, [reviewLayout]);
  const showReviewPane = () => { if (reviewLayout === 'single') setReviewLayout('stacked'); showBoardPaneOwnContent('review'); onSelectSurface('board'); };
  const onReviewProposal = pane.open;
  const onSelectRetainedReview = (runId: string, proposalId: string) => { pane.openIn(runId, proposalId); plane.selectRun(runId); };
  // Commands run from Jobs and Board; only Jobs shows the catalog, so only Jobs reads it without being asked.
  const artifactController = useDAGJobsArtifacts(client, { runId: activeSurface === 'jobs' ? selectedRun?.run_id ?? '' : plane.selectedRunId, enabled: enabled && ready, active: enabled && ready && (activeSurface === 'jobs' || activeSurface === 'board'), showing: activeSurface === 'jobs', onReviewProposal });
  const jobReviews = useDAGJobsReviews(client, selectedRun?.run_id, selectedRun?.revision);
  const runEvidence = selectedRun ? <DAGJobsRunEvidence run={selectedRun} artifacts={artifactController} /> : null;
  // Landing changes no run state, so the run's list takes each change's state from the review pane's newer read.
  const runWork = selectedRun ? <DAGJobsRunWork client={client} run={selectedRun} review={{ ...jobReviews, proposals: withObservedReviewStates(jobReviews.proposals, review.proposals) }} onReviewProposal={onReviewProposal} /> : null;
  const status = <ControlPlaneStatus plane={plane} />;
  const observationControls = <ControlPlaneObservation plane={plane} />;
  return {
    inlineReview: !pane.isShown && plane.snapshot?.run && (review.proposal ? plane.snapshot.run.run_id === review.proposal.run_id : review.error || review.loading) ? {
      conversationId: plane.snapshot.run.parent.conversation_id,
      revision: `${review.proposal?.proposal_id ?? ''}:${review.proposal?.revision ?? ''}:${review.error}:${review.loading}`,
      content: <ReviewPane model={review} embedded projection={{ agents: plane.snapshot?.agents, tasks: plane.snapshot?.run?.tasks }} onSelectRetained={onSelectRetainedReview} />,
    } : null,
    onOpenAlertRun, onOpenRun, commandJobs, selectedRunId: plane.selectedRunId, onSelectRun: plane.selectRun,
    runListObservation: runList,
    rulingBanner: <RulingBanner model={rulingBanner} />, rulingBannerState: rulingBanner, onRuleHold: rulingBanner.onRule,
    boardLayoutControl: <ReviewLayoutControl layout={reviewLayout} onChange={setReviewLayout} />,
    board: <>{status}<BoardReviewLayout layout={reviewLayout} reviewWanted={review.proposal !== null || review.leftNotice !== null || pane.isShown || Boolean(review.actionError)} review={<BoardReviewSlot model={review} onClose={pane.onClose} projection={{ agents: plane.snapshot?.agents, tasks: plane.snapshot?.run?.tasks }} onSelectRetained={onSelectRetainedReview} />} board={<div data-board-run-view="" tabIndex={-1} aria-label="Board run view"><BoardSurface active={activeSurface === 'board'} plane={boardPlane} client={client} onOpenConversation={onOpenConversation} onOpenJobs={onOpenJobs} dismissal={dismissal} taskActions={taskActions} observationBody={<ControlPlaneObservationBody plane={plane} />} runEvidence={runEvidence} runWork={runWork} policyParkFocusId={policyParkFocusId} rulingBannerState={rulingBanner} operations={boardWork?.operations} catalog={boardWork?.catalog} spendToday={boardWork?.spendToday} waitingCount={boardWork?.waitingCount} runningCount={boardWork?.runningCount} /></div>} /></>,
    teams: TEAMS_UI_RELEASED ? <>{status}<TeamsSurface observationControls={<>{teamsWorkerRoster}{observationControls}</>} plane={plane} client={client} onOpenConversation={onOpenConversation} onOpenJobs={onOpenJobs} projection={teamsController.projection} teamsError={teamsController.error} onTeamsSelectChannel={teamsController.onTeamsSelectChannel} onTeamsHistory={teamsController.onTeamsHistory} onTeamsSend={teamsController.onTeamsSend} onTeamsMarkRead={teamsController.onTeamsMarkRead} resolvedSend={teamsController.resolvedSend} pendingSendCount={teamsController.pendingCount} selectedRouteModel={selectedRouteModel} onChooseModel={onOpenChat} namedChannels={teamsChannels.activeChannels} /> </> : null,
    teamsChannels: TEAMS_UI_RELEASED ? teamsChannelsPage : null, onOpenTeamChannel,
    jobs: <>{status}<DAGJobsSurface active={activeSurface === 'jobs'} artifacts={artifactController} plane={plane} taskActions={taskActions} client={client} onOpenConversation={onOpenConversation} onOpenBoard={onOpenBoard} onAskPrime={onOpenChat} /></>
  };
}
