import { useBrowserPaneRecovery } from '../shell/useRemotePaneRecovery';
import { useLayoutEffect, useCallback, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';
import type { HostClient, HostReady } from '../bridge/client';
import type { ComposerOperation } from '../shell/composerTypes';
import type { RouteModelChoice } from '../shell/routeModelChoice';
import { DiagnosticsSection } from '../diagnostics/DiagnosticsSection';
import { useRecentProblems } from '../diagnostics/useRecentProblems';
import { RequestPolicyPanel } from './RequestPolicyPanel';
import { PricingPanel } from '../pricing/PricingPanel';
import { ProviderAccountsPanel } from './ProviderAccountsPanel';
import { StandingAgentsPanel } from './StandingAgentsPanel';
import type { StandingAgentDefinition } from '../bridge/configClient';
import './requestPolicy.css';
import { DAGRuns } from '../dag/DAGRuns';
import type { DAGJobsRunListObservation } from '../control-plane/useDAGJobsRunListObservation';
import { DAGHolds } from '../dag/DAGHolds';
import './adminSections.css';
import './adminControls.css';
import { sectionMatches } from './adminSearchIndex';
import { useAdminSearchFocus } from './useAdminSearchFocus';
import { useKeptTopology, type ProviderTopologyObservation } from './providerTopologyObservation';
import { GeneralPanel } from './GeneralPanel';
import { StoragePanel } from './StoragePanel';
import { StorageArchives } from './StorageArchives';
import type { ConversationArchiveActions } from '../shell/useConversationArchive';
import { SecureBrowsingPanel } from './SecureBrowsingPanel';
import { CredentialsAdminPanel, IntegrationsAdminPanel, MemoryBankAdminPanel, SessionsAdminPanel, ToolsAdminPanel } from './AdminRuntimePanels';
import { AlertsCeilingsSurface } from '../control-plane/AlertsCeilingsSurface';
import type { AlertNotifications } from '../control-plane/useAlertNotifications';
import type { ActivationNotice } from '../control-plane/alertActivation';
import type { AlertEvent } from '../bridge/generated/alerts.gen';
import type { MemoryBankController } from './useMemoryBankController';
import type { MemorySemanticController } from './useMemorySemanticController';
import type { MemoryIndexController } from './useMemoryIndexController';
import type { MemoryGraphMutationController } from './useMemoryGraphMutationController';
import { TEAMS_UI_RELEASED } from '../shell/releaseFeatures';

/** Canonical rail sections plus the two legacy deep links retained for Board. */
export type AdminSection = 'general' | 'providers' | 'agents' | 'teamsChannels' | 'sessions' | 'memory' | 'tools' | 'secureBrowsing' | 'integrations' | 'credentials' | 'diagnostics' | 'storage' | 'usage' | 'alerts' | 'runs';

const sections: readonly { id: AdminSection; label: string }[] = [
  { id: 'general', label: 'General' },
  { id: 'providers', label: 'Providers' },
  { id: 'agents', label: 'Agents' },
  ...(TEAMS_UI_RELEASED ? [{ id: 'teamsChannels' as const, label: 'Team channels' }] : []),
  { id: 'sessions', label: 'Sessions' },
  { id: 'memory', label: 'Memory Bank' },
  { id: 'tools', label: 'Tools & Sandbox' },
  { id: 'secureBrowsing', label: 'Secure browsing' },
  { id: 'integrations', label: 'Integrations' },
  { id: 'credentials', label: 'Credentials' },
  { id: 'diagnostics', label: 'Diagnostics' },
  { id: 'storage', label: 'Storage' },
  { id: 'usage', label: 'Usage & limits' },
  { id: 'alerts', label: 'Alerts & Ceilings' },
  { id: 'runs', label: 'Runs & worker controls' },
];

export interface AdminViewProps {
  readonly displayControls?: ReactNode;
  readonly memoryBank: MemoryBankController;
  readonly memorySemantic: MemorySemanticController;
  readonly memoryIndex: MemoryIndexController;
  readonly memoryGraph: MemoryGraphMutationController;
  readonly alerts?: AlertNotifications;
  /** State of a clicked OS notification whose target moved; the exact-event case navigates instead. */
  readonly alertActivation?: ActivationNotice | null;
  readonly onOpenAlertEvent?: (event: AlertEvent) => void;
  readonly client: HostClient;
  readonly operations?: readonly ComposerOperation[];
  readonly selectedRouteModel?: RouteModelChoice | null;
  readonly conversationId?: string;
  readonly ready?: HostReady | null;
  readonly bindings?: HostReady['bindings'];
  readonly onNewAgentConversation?: (definition: StandingAgentDefinition) => Promise<void> | void;
  readonly onResumeConversation?: (conversationId: string) => Promise<void>;
  readonly conversationArchive?: ConversationArchiveActions;
  readonly commandJobs?: ReactNode;
  readonly runListObservation?: DAGJobsRunListObservation;
  readonly teamsChannels?: ReactNode;
  readonly selectedRunId?: string;
  readonly onSelectRun?: (runId: string) => void;
  /** Open state of the Runs section's Holds and Job runs disclosures, held by the caller so they survive leaving Admin. */
  readonly holdsOpen?: boolean;
  readonly onHoldsOpenChange?: (open: boolean) => void;
  readonly jobRunsOpen?: boolean;
  readonly onJobRunsOpenChange?: (open: boolean) => void;
  readonly onProbeBoard?: () => void;
  readonly onOpenUsage?: () => void;
  readonly onOpenSetup?: () => void;
  /** Shows the Browser stage, where a sign-in's secure tab opens. */
  readonly onOpenBrowser?: () => void;
  readonly topology: ProviderTopologyObservation;
  /** The agent whose heartbeats the Agents section shows next; onAgentFocused clears it once handled. */
  readonly agentFocus?: string;
  readonly onAgentFocused?: () => void;
  readonly section?: AdminSection;
  readonly onSectionChange?: (section: AdminSection) => void;
}

export function AdminView({ displayControls, client, memoryBank, memorySemantic, memoryIndex, memoryGraph, alerts, alertActivation, onOpenAlertEvent, conversationId, ready, bindings = [], onNewAgentConversation, onResumeConversation, conversationArchive, commandJobs, runListObservation, teamsChannels, selectedRunId, onSelectRun, holdsOpen, onHoldsOpenChange, jobRunsOpen, onJobRunsOpenChange, onOpenUsage, onOpenSetup, onOpenBrowser, topology: observed, agentFocus, onAgentFocused, section, onSectionChange }: AdminViewProps) {
  const topology = useKeptTopology(observed);
  const [localSection, setLocalSection] = useState<AdminSection>('general');
  const [query, setQuery] = useState('');
  const requestedSection = section ?? localSection;
  const activeSection = requestedSection === 'teamsChannels' && !TEAMS_UI_RELEASED ? 'general' : requestedSection;
  const recovery = useBrowserPaneRecovery();
  useLayoutEffect(() => { recovery?.setAdminSection(activeSection); }, [recovery, activeSection]);
  const setActiveSection = onSectionChange ?? setLocalSection;
  const providerCount = topology.view?.accounts.length;
  const diagnosticsState = useRecentProblems(client, activeSection === 'diagnostics');
  const diagnosticsCount = diagnosticsState.unseen;
  const visibleSections = sections.filter((item) => sectionMatches(item.label, item.id, query));
  const bodyRef = useRef<HTMLDivElement>(null);
  const [searchRequest, setSearchRequest] = useState<{ query: string; id: number } | null>(null);
  // The sections share one scrolling panel: a section opens at its top, or where you left it. A search result or a focused agent scrolls after this.
  const leftAt = useRef<Partial<Record<AdminSection, number>>>({});
  useLayoutEffect(() => { bodyRef.current?.scrollTo(0, leftAt.current[activeSection] ?? 0); }, [activeSection]);
  const searchAnnouncement = useAdminSearchFocus(bodyRef, activeSection, searchRequest);
  // A panel reports whether it holds edits it has not saved; the rail badges that section.
  // While it does, the panel stays mounted (hidden) after you open another section, so the draft and the badge survive.
  const [unsaved, setUnsaved] = useState<Readonly<Partial<Record<AdminSection, boolean>>>>({});
  const keepGeneral = activeSection === 'general' || unsaved.general === true;
  const keepAgents = activeSection === 'agents' || unsaved.agents === true;
  const onGeneralUnsaved = useCallback((value: boolean) => setUnsaved((current) => current.general === value ? current : { ...current, general: value }), []);
  const onAgentsUnsaved = useCallback((value: boolean) => setUnsaved((current) => current.agents === value ? current : { ...current, agents: value }), []);
  // The rail is a vertical tablist with manual activation: one tab stop (the focused tab), arrows/Home/End move focus, Enter/Space opens.
  const [railFocus, setRailFocus] = useState<AdminSection | null>(null);
  const railStop = visibleSections.some((item) => item.id === railFocus) ? railFocus : visibleSections.some((item) => item.id === activeSection) ? activeSection : visibleSections[0]?.id;
  const onRailKey = (event: KeyboardEvent<HTMLElement>) => {
    const ids = visibleSections.map((item) => item.id); const at = ids.indexOf(railStop as AdminSection);
    const next = event.key === 'ArrowDown' ? ids[(at + 1) % ids.length] : event.key === 'ArrowUp' ? ids[(at - 1 + ids.length) % ids.length] : event.key === 'Home' ? ids[0] : event.key === 'End' ? ids[ids.length - 1] : undefined;
    if (next === undefined) return;
    event.preventDefault(); setRailFocus(next); document.getElementById(`admin-section-${next}`)?.focus();
  };
  const openSection = (id: AdminSection) => { leftAt.current[activeSection] = bodyRef.current?.scrollTop ?? 0; setActiveSection(id); setSearchRequest(query.trim() === '' ? null : { query, id: (searchRequest?.id ?? 0) + 1 }); };
  return <div className="adminView">
    <aside className="adminView__rail" aria-label="Admin sections">
      <div className="adminView__search"><label htmlFor="admin-section-search">Search settings</label><div className="adminView__searchBox"><svg aria-hidden="true" viewBox="0 0 16 16"><circle cx="7" cy="7" r="4.4" /><path d="M10.4 10.4 14 14" /></svg><input id="admin-section-search" type="search" value={query} placeholder="Search settings" onChange={(event) => setQuery(event.target.value)} /></div><p className="adminView__srOnly" role="status">{query.trim() === '' ? '' : `${visibleSections.length} of ${sections.length} sections match`}</p></div>
      <nav className="adminView__nav" role="tablist" aria-orientation="vertical" aria-label="Admin sections" onKeyDown={onRailKey}>
        {visibleSections.map((item) => { const badge = item.id === 'providers' && providerCount !== undefined ? String(providerCount) : item.id === 'diagnostics' && diagnosticsCount > 0 ? String(diagnosticsCount) : undefined; return <button key={item.id} id={`admin-section-${item.id}`} type="button" title={item.label} role="tab" aria-selected={activeSection === item.id} aria-controls="admin-section-panel" tabIndex={railStop === item.id ? 0 : -1} onFocus={() => setRailFocus(item.id)} className={activeSection === item.id ? 'adminView__navButton adminView__navButton--selected' : 'adminView__navButton'} onClick={() => openSection(item.id)}><span>{item.label}</span>{unsaved[item.id] ? <span className="adminView__unsaved" role="img" aria-label="Unsaved changes" /> : null}{badge ? <span aria-label={item.id === 'diagnostics' ? `${badge} unseen problems` : undefined} className={item.id === 'diagnostics' ? 'adminView__badge adminView__badge--error' : 'adminView__badge adminView__badge--plain'}>{badge}</span> : null}</button>; })}
      </nav>
    </aside>
    <main className="adminView__main">
      <div className="adminView__body" ref={bodyRef} id="admin-section-panel" role="tabpanel" aria-labelledby={`admin-section-${activeSection}`}>
        <p className="adminView__srOnly" role="status">{searchAnnouncement}</p>
        {keepGeneral && <div hidden={activeSection !== 'general'}><GeneralPanel visible={activeSection === 'general'} onUnsavedChange={onGeneralUnsaved} client={client} displayControls={displayControls} headerAction={onOpenSetup && <div className="adminView__sectionAction"><button type="button" onClick={onOpenSetup}>Open setup wizard</button></div>} /></div>}
        {activeSection === 'providers' && <section className="adminView__section" aria-labelledby="admin-providers-heading"><header className="adminView__pageHeader"><h1 id="admin-providers-heading">Providers</h1></header><ProviderAccountsPanel client={client} observation={topology} /></section>}
        {keepAgents && <section className="adminView__section" hidden={activeSection !== 'agents'} aria-labelledby="admin-agents-heading"><header className="adminView__pageHeader"><h1 id="admin-agents-heading">Agents</h1><p>Manage standing agent identities and instructions.</p></header><StandingAgentsPanel focusAgent={agentFocus} onAgentFocused={onAgentFocused} onUnsavedChange={onAgentsUnsaved} client={client} topology={topology} onNewAgentConversation={onNewAgentConversation} /></section>}
        {activeSection === 'teamsChannels' && teamsChannels}
        {activeSection === 'usage' && <section className="adminView__section" aria-labelledby="admin-usage-heading"><header className="adminView__pageHeader"><h1 id="admin-usage-heading">Usage &amp; limits</h1><p title="Review configured request ceilings and observed account attribution.">Review request limits and observed account usage.</p></header>{onOpenUsage && <div className="adminView__sectionAction"><button type="button" onClick={onOpenUsage}>Open usage details</button></div>}<RequestPolicyPanel client={client} /><PricingPanel client={client} /></section>}
        {activeSection === 'alerts' && <AlertsCeilingsSurface client={client} notifications={alerts} activation={alertActivation} onOpenEvent={onOpenAlertEvent} active={activeSection === 'alerts'} onOpenUsage={onOpenUsage} />}
        {activeSection === 'storage' && <StoragePanel client={client} archives={conversationArchive && onResumeConversation &&
          <StorageArchives client={client} conversations={conversationArchive} onOpenConversation={onResumeConversation} />} />}
        {activeSection === 'diagnostics' && <DiagnosticsSection client={client} active reply={diagnosticsState.reply} error={diagnosticsState.error} unseen={diagnosticsCount} />}
        {activeSection === 'runs' && <section className="adminView__section" aria-labelledby="admin-runs-heading"><header className="adminView__pageHeader"><h1 id="admin-runs-heading" tabIndex={-1}>Runs &amp; worker controls</h1></header><DAGHolds client={client} open={holdsOpen} onOpenChange={onHoldsOpenChange} /><DAGRuns client={client} ready={ready} bindings={bindings} onResumeConversation={onResumeConversation} selectedRunId={selectedRunId} onSelectRun={onSelectRun} runListObservation={runListObservation} open={jobRunsOpen} onOpenChange={onJobRunsOpenChange} />{commandJobs}</section>}
        {activeSection === 'memory' && <MemoryBankAdminPanel client={client} controller={memoryBank} semantic={memorySemantic} index={memoryIndex} graph={memoryGraph} />}
        {activeSection === 'sessions' && <SessionsAdminPanel client={client} ready={ready} topology={topology} conversationId={conversationId} onResumeConversation={onResumeConversation} />}
        {activeSection === 'tools' && <ToolsAdminPanel client={client} ready={ready} topology={topology} />}
        {activeSection === 'secureBrowsing' && <SecureBrowsingPanel client={client} onOpenBrowser={onOpenBrowser} />}
        {activeSection === 'integrations' && <IntegrationsAdminPanel client={client} ready={ready} topology={topology} />}
        {activeSection === 'credentials' && <CredentialsAdminPanel client={client} topology={topology} />}
      </div>
    </main>
  </div>;
}

export default AdminView;
