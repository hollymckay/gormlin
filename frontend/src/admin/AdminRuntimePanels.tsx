import { useCallback, useEffect, useState } from 'react';
import { subscribePushedRead } from '../bridge/stateTopic';
import type { HostClient, HostReady } from '../bridge/client';
import type { ProviderTopologyObservation } from './providerTopologyObservation';
import type { ConfigView } from '../bridge/configClient';
import type { ConversationCatalog as ConversationCatalogReply } from '../bridge/generated/conversation.gen';
import type { ProviderTopologyCredential, ProviderTopology } from '../bridge/generated/providers.gen';
import { currentProviderTopology } from '../bridge/providerCatalog';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { useAnnouncer } from '../shell/useAnnouncer';
import { providerName, routeKind, providerRouteState, providerAccountRows } from './providerAccounts';
import { vendorName } from './vendorName';
import { ToolRegistryList } from './ToolRegistryList';
import { accountSource } from './providerAccountSource';
import { ProviderAccountActions } from './ProviderAccountActions';
import { ProviderAddAccountForm } from './ProviderAddAccountForm';
import { ExecRuntimesSettings } from './ExecRuntimesSettings';
import { SecurityPanel } from './SecurityPanel';
import { ReviewAttributionSettings } from './ReviewAttributionSettings';
import { SkillsDirectorySettings } from './SkillsDirectorySettings';
import { PalaceToolFacesSettings } from './PalaceToolFacesSettings';
import { PalaceProfilesSettings } from './PalaceProfilesSettings';
import { RoutePoolsSettings } from './RoutePoolsSettings';
import { MCPServersSettings } from './MCPServersSettings';
import { Ms365TeamsPanel } from './Ms365TeamsPanel';
import { DiscordAdminPanel } from './DiscordAdminPanel';
import { WebSearchKeyCard } from './WebSearchKeyCard';
import { useSessionTokens, sessionTokenText } from './useSessionTokens';
import { credentialExpiryText } from './credentialExpiry';
import { useAddAccount } from './useAddAccount';
import { adminErrorText } from './adminErrorText';
import './providerAccounts.css';
export { MemoryBankAdminPanel } from './MemoryBankAdminPanel';

interface RuntimePanelProps {
  readonly client: HostClient;
  readonly ready?: HostReady | null;
  readonly topology: ProviderTopologyObservation;
  readonly conversationId?: string;
  readonly onResumeConversation?: (conversationId: string) => Promise<void>;
}

function useConfig(client: HostClient) {
  const [config, setConfig] = useState<ConfigView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const load = async () => {
    try { setConfig(await client.readConfig()); setError(null); }
    catch (cause) { setError(adminErrorText(cause, 'Configuration readback failed.')); }
  };
  // Reads now and on every pushed config revision.
  useEffect(() => subscribePushedRead(client, 'config', load), [client]);
  return { config, error, load };
}

function Notice({ children }: { readonly children: string }) {
  return <p className="adminRuntime__notice">{children}</p>;
}

function topologyStateIndicator(value: ProviderTopology['runtime_state']) {
  if (value === 'active') return stateFor('healthy');
  if (value === 'held') return stateFor('holding');
  if (value === 'closed') return stateFor('cancelled');
  if (value === 'unavailable') return stateFor('unavailable');
  return stateFor('pending');
}

const WORKSPACE_SOURCE_WORDS: Readonly<Record<string, string>> = { 'git-toplevel': 'Top of the Git repository', 'launch-dir': 'Folder Gormlin was started from', 'default-folder': 'Folder Gormlin made in your home, because it was started without a folder', override: 'Set explicitly' };
const workspaceSourceWords = (source: string | undefined): string => source ? WORKSPACE_SOURCE_WORDS[source] ?? 'Unavailable' : 'Unavailable';

export function ToolsAdminPanel({ client, ready }: RuntimePanelProps) {
  const { config, error, load } = useConfig(client);
  const [executable, setExecutable] = useState('');
  const [argumentsText, setArgumentsText] = useState('');
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const { announce } = useAnnouncer();
  useEffect(() => { if (config) { setExecutable(config.general.editor_executable); setArgumentsText(config.general.editor_arguments.join('\n')); } }, [config]);
  const saveEditor = async () => {
    if (!config) return;
    setBusy(true); setStatus(null);
    try {
      const receipt = await client.applyConfig({ patch: { general: { editor_executable: executable, editor_arguments: argumentsText.split(/\r?\n/).filter((value) => value !== '') } } });
      if (receipt.outcome !== 'applied') { setStatus((receipt.message || receipt.outcome)); return; }
      setStatus('Editor settings saved.'); announce('polite', 'Editor settings saved.'); await load();
    } catch (cause) { setStatus(adminErrorText(cause, 'Editor settings could not be saved.')); }
    finally { setBusy(false); }
  };
  const tools = ready?.registered_tools ?? [];
  return <section className="adminView__section" aria-labelledby="admin-tools-heading"><header className="adminView__pageHeader"><h1 id="admin-tools-heading">Tools &amp; Sandbox</h1><p title="Host tool context and the explicit editor process boundary.">Host tool context and the editor process boundary.</p></header>{error && <Notice>{error}</Notice>}<div className="adminRuntime__card"><h2>Registered tools</h2>{tools.length === 0 ? <Notice>No registered tools were advertised by the host.</Notice> : <ToolRegistryList tools={tools} />}<p className="adminRuntime__help" title="These names and descriptions come from the live host registry. Permission rules, sandboxes and egress are set under Security below.">Permission rules, sandboxes and egress are under Security.</p></div><div className="adminRuntime__card"><h2>Workspace</h2><dl><dt>Resolved root</dt><dd><code>{ready?.workspace_root || 'Unavailable'}</code></dd><dt>Source</dt><dd>{workspaceSourceWords(ready?.workspace_source)}</dd></dl></div><div className="adminRuntime__card"><h2>Editor</h2><label className="adminRuntime__field">Executable<input value={executable} onChange={(event) => setExecutable(event.target.value)} disabled={busy} placeholder="Absolute executable path" /></label><label className="adminRuntime__field">Arguments, one per line<textarea value={argumentsText} onChange={(event) => setArgumentsText(event.target.value)} disabled={busy} rows={3} /></label><p className="adminRuntime__help" title="Arguments are preserved as argv entries. The host never parses a shell command string.">Each line is one argument, passed through unparsed.</p><button type="button" onClick={() => void saveEditor()} disabled={busy || !config}>Save editor settings</button>{status && <p role="status" className="adminRuntime__status">{status}</p>}</div><SecurityPanel client={client} config={config} reload={load} /><ExecRuntimesSettings client={client} /><ReviewAttributionSettings client={client} /></section>;
}

const SESSION_MODE_WORDS: Readonly<Record<string, string>> = { auto: 'Resume the last chat', manual: 'Start a new chat' };

export function SessionsAdminPanel({ ready, conversationId, onResumeConversation, client }: RuntimePanelProps) {
  const { config, error } = useConfig(client);
  const [catalog, setCatalog] = useState<ConversationCatalogReply | null>(null);
  const [catalogError, setCatalogError] = useState<string | null>(null);
  const [catalogBusy, setCatalogBusy] = useState(false);
  // No cursor reads the newest page; a cursor appends the next older page.
  const loadCatalog = useCallback(async (cursor?: string) => {
    setCatalogBusy(true);
    try {
      const page = await client.conversationCatalog({ limit: 100, ...(cursor === undefined ? {} : { cursor }) });
      setCatalog((current) => {
        if (cursor === undefined || current === null) return page;
        const seen = new Set(current.conversations.map((entry) => entry.conversation_id));
        return { ...page, conversations: [...current.conversations, ...page.conversations.filter((entry) => !seen.has(entry.conversation_id))] };
      });
      setCatalogError(null);
    } catch (cause) { setCatalogError(adminErrorText(cause, 'The conversation list could not be read.')); }
    finally { setCatalogBusy(false); }
  }, [client]);
  useEffect(() => { void loadCatalog(); }, [loadCatalog]);
  const sessionTokens = useSessionTokens(client);
  const agents = config?.standing_agents.filter((agent) => agent.enabled) ?? [];
  const agentName = (id: string | undefined): string => !id ? 'None' : config?.standing_agents.find((agent) => agent.standing_agent_id === id)?.display_name || id;
  const titleOf = (id: string | undefined): string => {
    if (!id) return 'None';
    const entry = catalog?.conversations.find((item) => item.conversation_id === id);
    return entry === undefined ? 'Not in the conversations loaded below' : `${entry.title || 'Untitled conversation'} · ${agentName(entry.standing_agent_id)}`;
  };
  const mode = config?.general.session_mode;
  return <section className="adminView__section" aria-labelledby="admin-sessions-heading"><header className="adminView__pageHeader"><h1 id="admin-sessions-heading">Sessions</h1><p title="Which conversation is open, each agent's main conversation, and what Gormlin opens when it starts.">Which chat is open, and how sessions start.</p></header>{error && <Notice>{error}</Notice>}<div className="adminRuntime__card"><dl><dt>When Gormlin starts</dt><dd>{mode ? SESSION_MODE_WORDS[mode] ?? mode : 'Unavailable'}</dd><dt>Attached agent</dt><dd>{ready ? agentName(ready.standing.standing_agent_id) : 'Unavailable'}</dd><dt>Open conversation</dt><dd>{titleOf(conversationId)}</dd><dt>Agent's main conversation</dt><dd>{ready ? titleOf(ready.standing.conversation_id) : 'Unavailable'}</dd><dt>Enabled agents</dt><dd>{config ? agents.length : 'Unavailable'}</dd></dl>{conversationId && onResumeConversation && <button type="button" onClick={() => void onResumeConversation(conversationId)}>Open selected conversation</button>}</div><div className="adminRuntime__card"><div className="adminRuntime__cardHeader"><h2>Conversations</h2><button type="button" onClick={() => { void loadCatalog(); void sessionTokens.reload(); }} disabled={catalogBusy}>{catalogBusy ? 'Refreshing…' : 'Refresh list'}</button></div>{catalogError && <Notice>{catalogError}</Notice>}{sessionTokens.error && <Notice>{sessionTokens.error}</Notice>}{sessionTokens.status && <p>{sessionTokens.status}</p>}<span className="adminView__srOnly" role="status" aria-live="polite" aria-atomic="true">{sessionTokens.announcement}</span>{!catalog && !catalogError && <Notice>Reading conversations…</Notice>}{catalog && catalog.conversations.length === 0 ? <Notice>No conversations yet.</Notice> : catalog && <ul className="adminRuntime__list adminRuntime__list--catalog">{catalog.conversations.map((entry) => <li key={entry.conversation_id}><strong title={entry.title || 'Untitled conversation'}>{entry.title || 'Untitled conversation'}</strong><span>{entry.is_current_agent_main ? `Main conversation of ${agentName(entry.standing_agent_id)}` : agentName(entry.standing_agent_id)}</span><span title="Token figures for each conversation come from usage records; the Usage page shows the totals.">{sessionTokenText(sessionTokens.tokens, entry.conversation_id, sessionTokens.stale)}</span>{entry.conversation_id === conversationId ? <span className="adminRuntime__selected">Open now</span> : onResumeConversation && <button type="button" onClick={() => void onResumeConversation(entry.conversation_id)}>Resume</button>}</li>)}</ul>}{catalog?.next_cursor && <button type="button" onClick={() => void loadCatalog(catalog.next_cursor ?? undefined)} disabled={catalogBusy}>{catalogBusy ? 'Loading…' : 'Older conversations'}</button>}</div></section>;
}

export function IntegrationsAdminPanel({ client, topology, ready }: RuntimePanelProps) {
  const view = topology.view;
  return <section className="adminView__section" aria-labelledby="admin-integrations-heading"><header className="adminView__pageHeader"><h1 id="admin-integrations-heading">Integrations</h1><p title="Configured provider integrations observed by the host topology authority, and Palace MCP faces this host configures.">Provider integrations and Palace MCP faces.</p></header>
    <WebSearchKeyCard client={client} />
    <PalaceToolFacesSettings client={client} ready={ready} />
    <PalaceProfilesSettings client={client} />
    <RoutePoolsSettings client={client} topology={topology} />
    <Ms365TeamsPanel client={client} />
    <MCPServersSettings client={client} />
    <DiscordAdminPanel client={client} />
    {!view ? <Notice>{topology.error || 'Provider topology has not been observed yet.'}</Notice> : <div className="adminRuntime__card"><dl><dt>Providers</dt><dd>{view.vendors.length}</dd><dt>Accounts</dt><dd>{view.accounts.length}</dd><dt>Routes</dt><dd>{view.routes.length}</dd><dt>State</dt><dd><StatusIndicator state={topologyStateIndicator(view.runtime_state)} /></dd></dl><button type="button" onClick={() => void topology.refresh()} disabled={topology.busy}>Refresh integration state</button></div>}
    <SkillsDirectorySettings client={client} />
  </section>;
}

interface CredentialRow {
  readonly credential: ProviderTopologyCredential;
  readonly provider: string;
  readonly label: string;
  readonly kind: string;
  readonly state: ReturnType<typeof stateFor>;
  readonly cause?: string;
  readonly expiresAt?: string;
}

// One row per credential the host actually reports; nothing here is asked of
// the operator, and no field is shown unless the topology observed it.
function credentialRow(credential: ProviderTopologyCredential, view: ProviderTopology, current: boolean): CredentialRow {
  const account = view.accounts.find((item) => item.account_id === credential.account_id);
  const route = view.routes.find((item) => item.credential_reference_id === credential.credential_reference_id);
  const routes=view.routes.filter(item=>item.credential_reference_id===credential.credential_reference_id);
  const unavailable=routes.find(item=>item.availability==='unavailable');
  const activeRoutes=routes.filter(item=>item.availability==='active');
  const activeNeedsAttention=activeRoutes.some(item=>item.readiness==='needs_attention');
  const activeReady=activeRoutes.length>0&&activeRoutes.every(item=>item.readiness==='ready');
  const vendor = view.vendors.find((item) => item.vendor_id === account?.vendor_id);
  const state = !credential.enabled ? stateFor('unavailable')
    : activeRoutes.length>0?stateFor(!current?'pending':activeNeedsAttention?'unavailable':activeReady?'healthy':'pending')
    : unavailable?stateFor('unavailable'):route?providerRouteState(route):stateFor('pending');
  return {
    credential, state,
    provider: vendorName(vendor?.label, providerName(route?.route_type_id ?? '')),
    label: account?.label ?? 'No account uses this credential',
    kind: routeKind(route?.route_type_id ?? ''),
    ...(credentialExpiryText(credential) ? { expiresAt: credentialExpiryText(credential) } : {}),
    ...(unavailable ? {cause:unavailable.unavailable_message??unavailable.unavailable_cause} : {}),
  };
}

// Credentials and Providers ask the same account question through one form.
function CredentialsAddAccountArea({ client, revision, taken, adding, view, refreshTopology, onDone }: {
  readonly client: HostClient; readonly view: ProviderTopology | null;
  readonly revision: number; readonly taken: readonly string[]; readonly adding: boolean;
  readonly refreshTopology: ProviderTopologyObservation['refresh']; readonly onDone: () => void;
}) {
  const account = useAddAccount(client, adding, revision, taken, refreshTopology, false, view);
  return adding ? <ProviderAddAccountForm account={account} onDone={onDone} /> : null;
}

export function CredentialsAdminPanel({ client, topology }: RuntimePanelProps) {
  const view = topology.view;
  const [adding, setAdding] = useState(false);
  const current = Boolean(view && currentProviderTopology(view) && !topology.stale);
  const rows = view ? view.credentials.map((credential) => credentialRow(credential, view, current)) : [];
  const accountRows = view ? providerAccountRows(view) : [];
  const owner = (row: CredentialRow) => accountRows.find((account) => account.account.account_id === row.credential.account_id);
  const taken = view?.accounts.map((account) => account.label) ?? [];
  const revision = view?.config_revision ?? 0;
  const { config } = useConfig(client);
  const notices = config?.credential_notices ?? [];

  return <section className="adminView__section" aria-labelledby="admin-credentials-heading">
    <header className="adminView__pageHeader"><h1 id="admin-credentials-heading">Credentials</h1><p title="Credential references observed in the provider authority, and the same add-account path Providers uses.">Saved credential references, and how to add one.</p></header>
    {config?.credential_store && notices.length === 0 && <p className="adminRuntime__notice">Provider keys and MCP secrets are stored in {config.credential_store}.</p>}
    {notices.map((notice) => <p key={notice} className="adminRuntime__notice" role="alert">{notice}</p>)}
    {!view ? <Notice>{topology.error || 'Credential metadata has not been observed yet.'}</Notice> : <>
      <div className="adminRuntime__cardHeader">
        {!adding && <button type="button" onClick={() => setAdding(true)}>Add credential</button>}
      </div>
      {adding && <CredentialsAddAccountArea client={client} revision={revision} taken={taken} adding={adding} view={view}
        refreshTopology={topology.refresh} onDone={() => setAdding(false)} />}
      {rows.length === 0 ? <Notice>No credential references are configured.</Notice> : <ul className="adminRuntime__list adminRuntime__list--credentials">
        {rows.map((row) => <li key={row.credential.credential_reference_id}>
          <StatusIndicator state={row.state} />
          <strong>{row.provider}</strong>
          <span>{row.label}{row.kind ? ` · ${row.kind}` : ''}</span>
          {row.cause && <span className="providerAccounts__cause">{row.cause}</span>}
          {row.expiresAt && <span>{row.expiresAt}</span>}
          {owner(row) && <details className="adminRuntime__credentialManage">
            <summary>Replace or remove</summary>
            <ProviderAccountActions client={client} row={owner(row)!}
              source={accountSource(view, owner(row)!)} onChanged={() => topology.refresh()} onSignedIn={() => topology.refresh()} />
          </details>}
        </li>)}
      </ul>}
    </>}
  </section>;
}
