import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactElement } from 'react';
import { StatusIndicator } from '../primitives/status-indicator';
import { stateFor } from '../state-vocab';
import type { BrowserControlAction, BrowserControlOptions } from './browserSchemas';
import type { BrowserControlApi } from './browserControl';
import { BrowserChrome } from './BrowserChrome';
import { takeWheelAvailable } from './browserOwnerActions';
import { BrowserJSDialog } from './BrowserJSDialog';
import { BrowserPrivateHome, BrowserPrivatePopupNotice, isPrivateHomeAddress } from './BrowserPrivateHome';
import { BrowserSecureCaptureWithheld } from './BrowserSecureCaptureWithheld';
import { BrowserCloseStatus } from './BrowserCloseStatus';
import { DefaultBrowserOffer } from './DefaultBrowserOffer';
import { sourceProgressText } from './browserSourceProgress';
import { useBrowserTrailLayout } from './useBrowserTrailLayout';
import { useDisplayDefaults } from '../shell/displayDefaults';
import type { BrowserAnswerState, BrowserAskTarget } from './useBrowserAnswer';
import { useBrowserAgentNames } from './useBrowserAgentNames';
import './BrowserSurface.css';

const PRIME_AGENT_ID = 'agent:prime:main';

interface BrowserSurfaceProps {
  readonly hostRef: (node: HTMLDivElement | null) => void;
  readonly attachedNote: string;
  readonly browser: BrowserControlApi;
  readonly onAsk?: (prompt: string, observedURL: string, conversationId?: string) => string | null;
  readonly askTargets?: readonly BrowserAskTarget[];
  readonly askTargetId?: string | null;
  readonly answer?: BrowserAnswerState | null;
  /** The standing agent that wrote the diff under review, so the address bar can offer to ask it. */
  readonly reviewAuthorAgentId?: string;
}

function ownerIndicator(state: BrowserControlApi['state']['input_owner']['state']) {
  if (state === 'agent') return stateFor('running');
  if (state === 'transition') return stateFor('pending');
  if (state === 'unavailable') return stateFor('unavailable');
  return stateFor('healthy');
}

function inputOwnerStatus(state: BrowserControlApi['state']['input_owner']['state']): string {
  if (state === 'human') return 'Human input is restored.';
  if (state === 'agent') return 'An agent is driving.';
  if (state === 'transition') return 'Input ownership is changing.';
  return 'Browser input is unavailable.';
}

export function BrowserSurface({ hostRef, attachedNote, browser, onAsk, answer, askTargets, askTargetId, reviewAuthorAgentId }: BrowserSurfaceProps): ReactElement {
  const { state, error, control } = browser;
  const [draft, setDraft] = useState('');
  const editingRef = useRef(false);
  const [busyActions, setBusyActions] = useState<ReadonlySet<BrowserControlAction>>(new Set());
  const displayDefaults = useDisplayDefaults();
  const trail = useBrowserTrailLayout(displayDefaults.browserSidebarCollapsedByDefault ?? undefined, displayDefaults.browserSidebarWidth);
  const owner = state.input_owner;
  const reportedLatchDurability = owner.latch_durability;
  const reportedLatchRevision = owner.latch_durability_revision;
  const hasLatchObservation = typeof reportedLatchRevision === 'number' && Number.isSafeInteger(reportedLatchRevision) && reportedLatchRevision > 0;
  const latchDurability = hasLatchObservation && (reportedLatchDurability === 'saved' || reportedLatchDurability === 'pending' || reportedLatchDurability === 'failed')
    ? reportedLatchDurability : 'unknown';
  const answerSelected = answer?.activeAnswerId !== null && answer?.activeAnswerId !== undefined;
  const activeTab = state.tabs.find((tab) => tab.id === state.active_tab_id);
  const privateHome = !answerSelected && activeTab?.private === true && isPrivateHomeAddress(state.url);
  const agentOwned = owner.state === 'agent';
  const transition = owner.state === 'transition';
  const closing = state.close !== null && state.close !== undefined;
  // The person's controls act even while an agent drives; the host tells that agent to re-read (gormlin:189).
  const navigationDisabled = closing;
  const agentLabel = useBrowserAgentNames([owner.owner?.standing_agent_id ?? '', ...state.history.map((entry) => entry.standing_agent_id ?? '')]);

  useEffect(() => {
    if (!editingRef.current && state.url !== undefined) setDraft(state.url);
  }, [state.url]);
  // What the address field holds in a secure tab, typed text included, never
  // stays there for another tab: the window can be captured by then.
  const activeSecure = activeTab?.secure === true;
  const secureTabId = activeSecure ? state.active_tab_id : '';
  const leftSecureTab = useRef(secureTabId);
  useLayoutEffect(() => {
    if (leftSecureTab.current !== '' && leftSecureTab.current !== secureTabId) setDraft(state.url ?? '');
    leftSecureTab.current = secureTabId;
  }, [secureTabId]);

  const invoke = (action: BrowserControlAction, url?: string, options?: BrowserControlOptions): void => {
    setBusyActions((previous) => new Set(previous).add(action));
    void control(action, url, options).catch(() => undefined).finally(() => setBusyActions((previous) => {
      const next = new Set(previous); next.delete(action); return next;
    }));
  };

  const unavailable = !state.attached || state.target_id === null || state.generation === null;
  const popupSettingDisabled = closing || unavailable || busyActions.has('set_private_popup_blocking') || busyActions.has('allow_private_popups');
  const navigationBusy = busyActions.has('navigate') || busyActions.has('home') || busyActions.has('back') || busyActions.has('forward') || busyActions.has('reload') || busyActions.has('stop');
  const ownerBusy = (action: BrowserControlAction) => busyActions.has(action);
  // A rejected navigation is the person's action not happening; an interrupted effect and a detached
  // browser are the host's own state and are not drawn.
  const requestNotice = state.navigation === null || state.navigation.outcome === 'issued' || state.navigation.outcome === 'accepted' || state.navigation.outcome === 'effect_interrupted' ? ''
    : `${state.navigation.action === 'stop' ? 'Stop' : 'Navigation'} request rejected.`;
  const statusText = (error === 'latch_persistence_failed' ? '' : error) || (answerSelected ? '' : state.error || requestNotice);
  // Loading is announced, never laid out: a row that comes and goes with the page's loading state resizes the page each time.
  const loadingAnnouncement = !answerSelected && state.loading ? 'Loading…' : '';
  const ownerLabel = owner.state === 'human' ? 'Human controls input'
    : owner.state === 'agent' ? 'Agent is driving'
      : owner.state === 'transition' ? 'Input ownership changing'
        : 'Browser input unavailable';
  // The owner arrives as a standing-agent id, which is not a name: the agent is named from the configuration's
  // standing agents; until a name is read the prime is "prime" and any other agent is "An agent".
  const ownerAgentId = owner.owner?.standing_agent_id;
  const ownerName = agentLabel(ownerAgentId) ?? (ownerAgentId === PRIME_AGENT_ID ? 'prime' : undefined);
  const browsingLabel = ownerName !== undefined ? `${ownerName} is browsing` : 'An agent is browsing';
  // The host attributes each observed read to its operation and target. Progress
  // belongs to the displayed target and to the operation the banner names (its
  // owner) only: a page read acquires no lease, so it never opens the banner or
  // restates owner state (owner state, not tool activity, drives UI).
  const observedProgress = state.source_progress ?? null;
  const progress = observedProgress !== null && observedProgress.target_id === state.target_id
    && observedProgress.generation === state.generation
    && observedProgress.operation_id === owner.owner?.operation_id ? observedProgress : null;
  // The banner is for who drives input and what the person can do about it; saving the Allow-agent
  // preference and actions still settling are the host's bookkeeping and never open it.
  const ownerVisible = owner.state !== 'human' || !owner.auto_acquire || owner.resumable || owner.previous_owner !== null;
  // Wire-driven, not gated to owner.state === 'human': a displaced operation can
  // stay resumable while a different acquisition currently owns input, and
  // "Watch it work" must co-present with "Take the wheel" in that case (both
  // shown together while an agent is browsing) rather than being exclusive.
  const resumable = owner.resumable && owner.previous_owner?.operation_id !== undefined;
  const takeoverAvailable = takeWheelAvailable(state);
  const stopAvailable = (agentOwned || transition) && owner.owner !== null;
  // A page dialog is the person's to answer whoever drives; only a detached browser cannot take the answer.
  const dialogLock = closing || !unavailable ? ''
    : 'The browser is not attached, so this dialog cannot be answered here.';

  const surfaceStyle = { '--browser-trail-width': trail.collapsed ? '0px' : `${trail.width}px` } as CSSProperties;
  return (
    <div ref={trail.surfaceRef} style={surfaceStyle} className={`browser-surface${answerSelected ? ' browser-surface--answer-selected' : ''}`}>
      <BrowserChrome
        state={state}
        searchURLPrefix={displayDefaults.browserSearchURLPrefix}
        draft={draft}
        onDraftChange={setDraft}
        onEditingChange={(editing) => { editingRef.current = editing; }}
        onSubmit={(event) => { event.preventDefault(); const url = draft.trim(); if (url !== '' && !navigationDisabled) invoke('navigate', url); }}
        onAction={(action, url, options) => invoke(action, url, options)}
        onAsk={onAsk}
        askTargets={askTargets}
        askTargetId={askTargetId}
        answer={answer}
        agentLabel={agentLabel}
        reviewAuthorAgentId={reviewAuthorAgentId}
        trailCollapsed={trail.collapsed}
        trailWidth={trail.width}
        trailMaxWidth={trail.maxWidth}
        onToggleTrail={() => trail.setCollapsed(!trail.collapsed)}
        onTrailWidthChange={trail.setWidth}
        onTrailWidthCommit={trail.commitWidth}
        navigationDisabled={navigationDisabled}
        dismissDisabled={state.target_id === null || state.generation === null}
        navigationBusy={navigationBusy}
        busyActions={busyActions}
      />
      <div className="browser-surface__notices">
        <DefaultBrowserOffer />
        {!answerSelected && activeTab?.private_popup_blocked && state.block_popups_in_private_tabs &&
          <BrowserPrivatePopupNotice disabled={popupSettingDisabled}
            onAllow={() => invoke('allow_private_popups', undefined, { tab_id: activeTab.id })} />}
        <BrowserCloseStatus state={state.close} pending={busyActions.has('retry_close')} onRetry={() => invoke('retry_close')} />
      </div>
      {ownerVisible && <section className={`browser-surface__owner browser-surface__owner--${owner.state}`} aria-label="Browser input ownership">
        <StatusIndicator state={ownerIndicator(owner.state)} />
        <span className="browser-surface__owner-copy">
          <strong>{agentOwned && ownerAgentId ? browsingLabel : ownerLabel}</strong>
          {progress !== null && <span className="browser-surface__owner-progress">
            <span className="browser-surface__owner-progress-text">{sourceProgressText(progress)}</span>
          </span>}
        </span>
        <span className="browser-surface__owner-actions">
          {takeoverAvailable && <button type="button" className="browser-surface__owner-button browser-surface__owner-button--primary" disabled={ownerBusy('take_wheel')} onClick={() => invoke('take_wheel')}>Take the wheel</button>}
          {resumable && <button type="button" className="browser-surface__owner-button" disabled={ownerBusy('resume_agent')} onClick={() => invoke('resume_agent')}>Watch it work</button>}
          {stopAvailable && <button type="button" className="browser-surface__owner-button" disabled={ownerBusy('stop_agent')} onClick={() => invoke('stop_agent')}>Stop agent</button>}
          {owner.state === 'human' && !owner.auto_acquire && <button type="button" className="browser-surface__owner-button" disabled={ownerBusy('allow_agent')} onClick={() => invoke('allow_agent')}>Allow agent</button>}
        </span>
      </section>}
      <span className="browser-surface__loading-announcement" role="status" aria-live="polite">{loadingAnnouncement}</span>
      {statusText !== '' && (
        <div className="browser-surface__status" role={error !== '' || state.error !== undefined ? 'alert' : 'status'} aria-live="polite">
          {statusText}
        </div>
      )}
      <BrowserJSDialog dialogs={state.js_dialogs ?? []} tabs={state.tabs} activeTabId={state.active_tab_id} closing={closing} lockedReason={dialogLock} onAction={(action, url, options) => invoke(action, url, options)} />
      <div ref={hostRef} data-browser-host role="region" aria-label="Browser page" className="stage__browser-host browser-surface__host" />
      {privateHome && <BrowserPrivateHome key={activeTab.id} readable={activeTab.agent_readable === true}
        disabled={closing || unavailable || busyActions.has('set_private_agent_access')}
        onChange={(readable) => invoke('set_private_agent_access', undefined, { tab_id: activeTab.id, agent_readable: readable })}
        popupsBlocked={state.block_popups_in_private_tabs === true}
        popupSettingDisabled={popupSettingDisabled}
        onPopupSettingChange={(blocked) => invoke('set_private_popup_blocking', undefined, { tab_id: activeTab.id, block_popups_in_private_tabs: blocked })} />}
      {!answerSelected && activeTab?.secure === true && activeTab.capture_withheld &&
        <BrowserSecureCaptureWithheld key={activeTab.id} message={activeTab.capture_withheld} />}
      <span className="gormlin-visually-hidden" aria-live="polite">{attachedNote}</span>
    </div>
  );
}

export default BrowserSurface;
