import { useOllamaSetup } from '../onboarding/useOllamaSetup';
import { OllamaSetupPanel } from '../onboarding/OllamaSetupPanel';
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { createPushedReadController, ReadInvalidated, throwReadFailures, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import type { HostClient } from '../bridge/client';
import type { ConfigView } from '../bridge/configClient';
import type { HostDiagnosticsReply } from '../bridge/generated/hostDiagnostics.gen';
import { ConfigToggle, UnavailableToggle, type GeneralToggleSpec, type ToggleKey } from './GeneralToggle';
import { ContextCompactionFields, compactionDirty, compactionDraft, compactionPolicy, type CompactionDraft } from './ContextCompactionFields';
import { TextSizeFields } from './TextSizeFields';
import { refreshDisplayDefaults } from '../shell/displayDefaults';
import { adminErrorText } from './adminErrorText';
import { EMBEDDING_TIMEOUT_DETAIL, embeddingTimeoutProblem } from './embeddingTimeout';
import { DefaultBrowserRow } from './DefaultBrowserRow';
import { EmbedderPicker, embedderDraftProblem, type PalaceEmbedderOption } from './EmbedderPicker';
import { DAGReplayCapacityFields, dagReplayCapacityError, type DAGReplayCapacityDraft } from './DAGReplayCapacityFields';
import { PersonNameFields } from './PersonNameFields';
import { normalizePersonName, personNameProblem } from '../onboarding/personName';
import './generalPanel.css';
type FieldKind = 'text' | 'select' | 'toggle';
type Draft = { homepage: string; composerHistory: string; searchPrefix: string; sidebarWidth: string; downloadFolder: string; loggingLevel: string; loggingFormat: string; loggingFilePath: string; loggingRetentionMiB: string; loggingRetentionDays: string; sessionMode: string; maxTokens: string; sessionBudget: string; thinkingLevel: string; temperature: string; memoryDirectory: string; memoryDatabase: string; embeddingURL: string; embeddingModel: string; embeddingKeepAlive: string; embeddingTimeout: string; embeddingAccount: string; embeddingContext: string; routingKeepAlive: string };
interface Field { readonly label: string; readonly span: 1 | 2 | 3 | 6; readonly kind?: FieldKind; readonly help?: string; /** The longer explanation: the help line’s tooltip, never on the page. */ readonly detail?: string; readonly options?: readonly string[]; readonly draftKey?: keyof Draft; readonly supported?: boolean; /** Paths and URLs are shown in the mono face. */ readonly mono?: boolean }
interface GeneralSection { readonly title: string; readonly description: string; readonly fields: readonly Field[]; readonly toggles?: readonly GeneralToggleSpec[] }
type Toggles = Record<ToggleKey, boolean | null>;
type LoggingObservation = HostDiagnosticsReply['recent']['logging'];
const NO_TOGGLES: Toggles = { showThinking: null, sidebarCollapsed: null, privateTabAgentAccess: null, blockPrivatePopups: null };
const TOGGLE_SECTION: Record<ToggleKey, string> = { showThinking: 'Thinking', sidebarCollapsed: 'Browser', privateTabAgentAccess: 'Browser', blockPrivatePopups: 'Browser' };
const OTHER_THINKING = '__other__';
const OPTION_LABELS: Readonly<Record<string, string>> = { provider_default: 'Model default' };
const optionLabel = (option: string): string => OPTION_LABELS[option] ?? option;
const SELECTS = { thinking: ['provider_default', 'minimal', 'low', 'medium', 'high', 'max'], level: ['trace', 'debug', 'info', 'warn', 'error'], format: ['text', 'json'], mode: ['auto', 'manual'] } as const;
const MIB = 1024 * 1024;
const emptyReplayCapacity: DAGReplayCapacityDraft = { totalMiB: '', records: '', perRunMiB: '' };
const replayCapacity = (config: ConfigView): DAGReplayCapacityDraft => ({ totalMiB: String(config.general.dag_replay_total_bytes / MIB), records: String(config.general.dag_replay_max_records), perRunMiB: String(config.general.dag_replay_per_run_bytes / MIB) });
const formatBytes = (bytes: number): string => bytes >= 1024 * MIB ? `${(bytes / (1024 * MIB)).toFixed(bytes % (1024 * MIB) === 0 ? 0 : 1)} GiB` : `${Math.round(bytes / MIB)} MB`;
const retentionText = (logging: LoggingObservation): string => logging.retention_error
  ? `Retention could not be read: ${logging.retention_error}`
  : `Keeping ${(logging.retention_keeping_seconds / 86400).toFixed(1)} days, ${Math.round(logging.retained_compressed_bytes / MIB)} MB of ${formatBytes(logging.observed_retention_budget_bytes)} (${logging.observed_retention_age_days}-day age cap).`;
const sections: readonly GeneralSection[] = [
  { title: 'Model defaults', description: 'Top-level fallback model selection and inference parameters.', fields: [
    { label: 'Primary agent ID', span: 2, help: 'The standing agent. Edit it under Admin › Agents.', detail: 'Live standing-agent identity from the attached host; durable definition edits belong under Admin › Agents.' }, { label: 'Max tokens', span: 2, draftKey: 'maxTokens', supported: true, help: 'Most output tokens in one reply.', detail: 'Captured when the next request is admitted. Claude requests are lowered to the model’s listed output limit, with a log warning. Not sent on Codex (ChatGPT subscription): Codex sets its own output limit; Gormlin still uses it to size its context reserve.' }, { label: 'Temperature', span: 2, draftKey: 'temperature', supported: true, help: 'Sampling temperature, 0 to 2.', detail: 'Captured when the next request is admitted. Claude applies it only on older models (Haiku 4.5, Sonnet/Opus 4.6 and earlier) when thinking is off, capped at 1; otherwise it is left off and the log says why. Not sent on Codex (ChatGPT subscription): Codex has no temperature setting. Ollama models keep their own temperature unless this is set to a value other than 1 or the agent sets one.' },
  ] },
  { title: 'Memory palace', description: 'Storage paths and embedding settings for the persistent memory layer.', fields: [
    { label: 'Database directory', span: 3, mono: true, draftKey: 'memoryDirectory', supported: true, help: 'Where memory is stored. Applies at the next start.', detail: 'Private Palace snapshot directory; applied for the next host start.' }, { label: 'Default database', span: 3, mono: true, draftKey: 'memoryDatabase', supported: true, help: 'Used when a tool call omits the db parameter.' },
    { label: 'Embedding ollama URL', span: 3, mono: true, draftKey: 'embeddingURL', supported: true, help: 'The Ollama used for embeddings.', detail: 'Used by the next embedding or semantic search, without restarting.' }, { label: 'Embedding model', span: 3, mono: true, draftKey: 'embeddingModel', supported: true, help: 'The model used for embeddings.' }, { label: 'Embedding keep-alive', span: 2, draftKey: 'embeddingKeepAlive', supported: true, help: 'Ollama keep_alive value (e.g. "0", "5m").', detail: 'Ollama keep-alive value captured by the next embedding or semantic search.' }, { label: 'Embedding timeout (s)', span: 2, draftKey: 'embeddingTimeout', supported: true, help: 'Seconds an embedding or search may take.', detail: EMBEDDING_TIMEOUT_DETAIL }, { label: 'Auto router keep-alive', span: 2, draftKey: 'routingKeepAlive', supported: true, help: 'Ollama keep_alive for the Auto router model: "30m" unloads it after 30 idle minutes, "-1m" keeps it loaded, "0" unloads it after every decision.', detail: 'Sent on every Auto router decision; a changed value is captured by the next decision, without restarting.' },
  ] },
  { title: 'Browser', description: 'Browser tab defaults.', fields: [
    { label: 'Homepage', span: 3, mono: true, draftKey: 'homepage', supported: true, help: 'The page the Home button opens.', detail: 'Used by the embedded Browser tab’s Home action live; a fresh session seeds its initial tab from this value.' },
    { label: 'Search engine', span: 3, mono: true, draftKey: 'searchPrefix', supported: true, help: 'URL prefix for query → search.', detail: 'Absolute HTTP(S) URL prefix. The escaped search text is appended as-is.' }, { label: 'Sidebar width', span: 2, draftKey: 'sidebarWidth', supported: true, help: 'History sidebar width, 180 to 360 pixels.', detail: 'Default trail width in CSS pixels (180–360). A saved width takes precedence.' },
    { label: 'Download folder', span: 6, mono: true, draftKey: 'downloadFolder', supported: true, help: 'Where downloads are saved. Blank uses your Downloads folder.', detail: 'Read at each download, no restart. Must be an existing folder Gormlin can write to; it is checked when you save and again at each download. A download that cannot be saved there stops with the reason in the Downloads list. Files keep the site name; a name already taken gets (1), (2) and so on.' },
  ], toggles: [
    { label: 'Sidebar collapsed by default', key: 'sidebarCollapsed', help: 'Start with the history sidebar closed.', detail: 'Initial state for a Browser history sidebar without a saved layout. Your saved width and collapsed choice take precedence.' },
    { label: 'Agents can read private tabs', key: 'privateTabAgentAccess', help: 'Starting setting for new private tabs. Change it for one tab on its Private Home.' },
    { label: 'Block popups in private tabs', key: 'blockPrivatePopups', help: 'Applies to all private tabs. You can also change it on Private Home.' },
  ] },
  { title: 'Logging', description: 'Where diagnostic output goes and how verbose it is.', fields: [
    { label: 'Level', span: 2, kind: 'select', options: SELECTS.level, draftKey: 'loggingLevel', supported: true, help: 'Default warn. Lowest level written.', detail: 'trace shows everything; debug adds diagnostic detail; info adds normal operation; warn (default) shows only problems; error shows only failures. Receipts are info lines, so they print only at info or lower. Modules named in debug modules go down to debug regardless. Below warn (or with any debug module on) logging is verbose and rolled log segments are kept for the last 6 hours or 256 MiB compressed, whichever is smaller.' }, { label: 'Format', span: 2, kind: 'select', options: SELECTS.format, draftKey: 'loggingFormat', supported: true, help: 'The log file format.', detail: 'Live file format. The prepared sink is swapped in without restarting Gormlin.' }, { label: 'File path', span: 2, mono: true, draftKey: 'loggingFilePath', supported: true, help: 'Blank uses logs/gormlin.log.jsonl.', detail: 'Live file target. Relative paths resolve under the active data root; blank uses logs/gormlin.log.jsonl.' },
    { label: 'Retention budget (MiB)', span: 2, draftKey: 'loggingRetentionMiB', supported: true, help: 'Disk space kept for old logs.', detail: 'Total compressed rotated-log budget. Logs older than Keep logs for (days) are also removed. The active file rotates at 8 MiB.' },
    { label: 'Keep logs for (days)', span: 2, draftKey: 'loggingRetentionDays', supported: true, help: 'Default 30. Older logs are deleted.', detail: 'Rotated logs older than this many days (1 to 3650) are deleted. Applies when you save, no restart. Shortening it deletes the older logs right away. The retention budget can delete logs sooner, and while the level is below warn only the last 6 hours are kept.' },
  ] },
  { title: 'Thinking', description: "Default reasoning depth for agents that don't specify their own.", fields: [{ label: 'Default thinking level', span: 2, kind: 'select', options: SELECTS.thinking, draftKey: 'thinkingLevel', supported: true, help: 'Used when the chat and the agent set none.', detail: 'Effort used when neither the chat nor the agent sets one, from the next request. On a model that lists effort levels, a value it does not list (including provider_default) is replaced by the model’s own default, then medium, then its first level; a model that lists no levels gets no effort setting. On Ollama routes a value is sent only when the model advertises exactly that thinking value; otherwise Ollama’s own default applies. The composer’s Thinking chip shows the level actually sent and where it came from.' }], toggles: [{ label: 'Show thinking by default', key: 'showThinking', help: 'Show model thinking expanded.', detail: 'On: model thinking appears expanded in the transcript. Off: each thinking block starts collapsed. Click it to read it. Nothing is hidden or removed.' }] },
  { title: 'Session', description: 'Boot behaviour for the chat session manager.', fields: [{ label: 'Default mode', span: 2, kind: 'select', options: SELECTS.mode, draftKey: 'sessionMode', supported: true, help: 'auto = resume last session; manual = blank slate.', detail: 'auto resumes the standing-route target; manual opens a fresh root on the next shell start.' }, { label: 'Session token budget', span: 2, draftKey: 'sessionBudget', supported: true, help: 'Warns at 80% and 100%. Empty means no budget.', detail: 'Input plus output tokens one conversation may use. Leave empty for no budget. A warning (in-app and toast) is raised once at 80% and once at 100%; it never holds or stops a turn. Takes effect on the next request.' }, { label: 'Message history', span: 2, draftKey: 'composerHistory', supported: true, help: 'Sent messages Up/Down recalls. Default 1024.', detail: 'How many sent messages the chat box keeps for Up and Down recall, 1 to 65536. Kept in this app’s local storage, shared by all chats. Lowering it drops the oldest at the next send.' }] },
];
const errorText = (cause: unknown): string => adminErrorText(cause, 'The settings host reply was unavailable.');
const fieldID = (section: string, label: string): string => `general-${section}-${label}`.toLowerCase().replace(/[^a-z0-9]+/g, '-');
const savedDraft = (config: ConfigView): Draft => ({ homepage: config.general.browser_homepage, composerHistory: String(config.general.composer_history_entries), searchPrefix: config.general.browser_search_url_prefix, sidebarWidth: String(config.general.browser_sidebar_width || ''), downloadFolder: config.general.browser_download_directory ?? '', loggingLevel: config.general.logging_level, loggingFormat: config.general.logging_format, loggingFilePath: config.general.logging_file_path, loggingRetentionMiB: String(Math.round(config.general.logging_retention_budget_bytes / MIB)), loggingRetentionDays: String(config.general.logging_retention_days), sessionMode: config.general.session_mode, maxTokens: String(config.general.max_tokens || ''), sessionBudget: String(config.general.session_budget_tokens || ''), thinkingLevel: config.general.thinking_level, temperature: String(config.general.temperature), memoryDirectory: config.general.memory_database_directory, memoryDatabase: config.general.memory_default_database, embeddingURL: config.general.memory_embedding_ollama_url, embeddingModel: config.general.memory_embedding_model, embeddingKeepAlive: config.general.memory_embedding_keep_alive, embeddingTimeout: String(config.general.memory_embedding_timeout || ''), embeddingAccount: config.general.memory_embedding_account_id ?? '', embeddingContext: String(config.general.memory_embedding_context_tokens || ''), routingKeepAlive: config.general.routing_decision_keep_alive });

function UnavailableField({ field, section }: { readonly field: Field; readonly section: string }) {
  const options = field.options ?? [];
  return <div className="generalPanel__field" style={{ gridColumn: `span ${field.span}` }}>
    <label className="generalPanel__label" htmlFor={fieldID(section, field.label)}>{field.label}<span className="generalPanel__dirty" aria-hidden="true" /></label>
    {field.kind === 'select' ? <select id={fieldID(section, field.label)} className="generalPanel__control" disabled value="" aria-label={`${field.label} unavailable`} onChange={() => undefined}><option value="">Unavailable</option>{options.map((option) => <option key={option} value={option}>{option}</option>)}</select> : <input id={fieldID(section, field.label)} className="generalPanel__control" disabled value="" placeholder="Unavailable" aria-label={`${field.label} unavailable`} readOnly />}
    {field.help && <span className="generalPanel__help" title={field.detail}>{field.help}</span>}
  </div>;
}

function ObservedField({ field, section, value, help }: { readonly field: Field; readonly section: string; readonly value: string | null; readonly help: string }) {
  const id = fieldID(section, field.label);
  return <div className="generalPanel__field" style={{ gridColumn: `span ${field.span}` }}>
    <label className="generalPanel__label" htmlFor={id}>{field.label}<span className="generalPanel__dirty" aria-hidden="true" /></label>
    <input id={id} className="generalPanel__control" value={value ?? ''} placeholder={value === null ? 'Unavailable' : undefined} aria-label={`${field.label}${value === null ? ' unavailable' : ''}`} readOnly disabled={value === null} />
    <span className="generalPanel__help">{help}</span>
  </div>;
}

export interface GeneralPanelProps {
  readonly client: HostClient;
  readonly visible?: boolean;
  readonly displayControls?: ReactNode;
  /** A page-level action shown in the header (the setup wizard), above the scrolling sections and clear of the sticky Save bar. */
  readonly headerAction?: ReactNode;
  /** Reports whether this page holds unsaved edits, so the Admin rail can badge it. */
  readonly onUnsavedChange?: (unsaved: boolean) => void;
}

export function GeneralPanel({ client, displayControls, headerAction, onUnsavedChange, visible = true }: GeneralPanelProps) {
  const ollama = useOllamaSetup(client); const [embedderOptions, setEmbedderOptions] = useState<readonly PalaceEmbedderOption[] | null>(null);
  const [config, setConfig] = useState<ConfigView | null>(null);
  const [draft, setDraft] = useState<Draft>({ homepage: '', composerHistory: '', searchPrefix: '', sidebarWidth: '', downloadFolder: '', loggingLevel: '', loggingFormat: '', loggingFilePath: '', loggingRetentionMiB: '', loggingRetentionDays: '', sessionMode: '', maxTokens: '', sessionBudget: '', thinkingLevel: '', temperature: '', memoryDirectory: '', memoryDatabase: '', embeddingURL: '', embeddingModel: '', embeddingKeepAlive: '', embeddingTimeout: '', embeddingAccount: '', embeddingContext: '', routingKeepAlive: '' });
  const [saved, setSaved] = useState<Draft>({ homepage: '', composerHistory: '', searchPrefix: '', sidebarWidth: '', downloadFolder: '', loggingLevel: '', loggingFormat: '', loggingFilePath: '', loggingRetentionMiB: '', loggingRetentionDays: '', sessionMode: '', maxTokens: '', sessionBudget: '', thinkingLevel: '', temperature: '', memoryDirectory: '', memoryDatabase: '', embeddingURL: '', embeddingModel: '', embeddingKeepAlive: '', embeddingTimeout: '', embeddingAccount: '', embeddingContext: '', routingKeepAlive: '' });
  const [replayDraft, setReplayDraft] = useState<DAGReplayCapacityDraft>(emptyReplayCapacity);
  const [replaySaved, setReplaySaved] = useState<DAGReplayCapacityDraft>(emptyReplayCapacity);
  const [personDraft, setPersonDraft] = useState('');
  const [personSaved, setPersonSaved] = useState('');
  const [loggingObservation, setLoggingObservation] = useState<LoggingObservation | null>(null);
  const [loggingObservationError, setLoggingObservationError] = useState<string | null>(null);
  const [toggles, setToggles] = useState<Toggles>(NO_TOGGLES);
  const [savedToggles, setSavedToggles] = useState<Toggles>(NO_TOGGLES);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [primaryAgentID, setPrimaryAgentID] = useState<string | null>(null);
  const [primaryAgentReadError, setPrimaryAgentReadError] = useState<string | null>(null);
  const toggleDirty = (key: ToggleKey): boolean => toggles[key] !== savedToggles[key];
  const [compaction, setCompaction] = useState<CompactionDraft | null>(null);
  const [savedCompaction, setSavedCompaction] = useState<CompactionDraft | null>(null);
  const compactionChanged = compaction !== null && savedCompaction !== null && compactionDirty(compaction, savedCompaction);
  const replayChanged = replayDraft.totalMiB !== replaySaved.totalMiB || replayDraft.records !== replaySaved.records || replayDraft.perRunMiB !== replaySaved.perRunMiB;
  const dirty = toggleDirty('showThinking') || toggleDirty('sidebarCollapsed') || toggleDirty('privateTabAgentAccess') || toggleDirty('blockPrivatePopups') || draft.homepage !== saved.homepage || draft.searchPrefix !== saved.searchPrefix || draft.sidebarWidth !== saved.sidebarWidth || draft.downloadFolder !== saved.downloadFolder || draft.loggingLevel !== saved.loggingLevel || draft.loggingFormat !== saved.loggingFormat || draft.loggingFilePath !== saved.loggingFilePath || draft.loggingRetentionMiB !== saved.loggingRetentionMiB || draft.loggingRetentionDays !== saved.loggingRetentionDays || draft.sessionMode !== saved.sessionMode || draft.sessionBudget !== saved.sessionBudget || draft.maxTokens !== saved.maxTokens || draft.thinkingLevel !== saved.thinkingLevel || draft.temperature !== saved.temperature || draft.memoryDirectory !== saved.memoryDirectory || draft.memoryDatabase !== saved.memoryDatabase || draft.embeddingURL !== saved.embeddingURL || draft.embeddingModel !== saved.embeddingModel || draft.embeddingKeepAlive !== saved.embeddingKeepAlive || draft.embeddingTimeout !== saved.embeddingTimeout || draft.embeddingAccount !== saved.embeddingAccount || draft.embeddingContext !== saved.embeddingContext || draft.routingKeepAlive !== saved.routingKeepAlive || compactionChanged;
  const dirtyFields = useMemo(() => [
    ...(draft.homepage !== saved.homepage ? ['Homepage'] : []),
    ...(draft.searchPrefix !== saved.searchPrefix ? ['Search engine'] : []),
    ...(draft.sidebarWidth !== saved.sidebarWidth ? ['Sidebar width'] : []),
    ...(draft.downloadFolder !== saved.downloadFolder ? ['Download folder'] : []),
    ...(draft.loggingLevel !== saved.loggingLevel ? ['Level'] : []),
    ...(draft.loggingFormat !== saved.loggingFormat ? ['Format'] : []),
    ...(draft.loggingFilePath !== saved.loggingFilePath ? ['File path'] : []),
    ...(draft.loggingRetentionMiB !== saved.loggingRetentionMiB ? ['Retention budget (MiB)'] : []), ...(draft.loggingRetentionDays !== saved.loggingRetentionDays ? ['Keep logs for (days)'] : []),
    ...(draft.sessionMode !== saved.sessionMode ? ['Default mode'] : []),
    ...(draft.sessionBudget !== saved.sessionBudget ? ['Session token budget'] : []),
    ...(draft.maxTokens !== saved.maxTokens ? ['Max tokens'] : []),
    ...(draft.thinkingLevel !== saved.thinkingLevel ? ['Default thinking level'] : []),
    ...(draft.temperature !== saved.temperature ? ['Temperature'] : []),
    ...(draft.memoryDirectory !== saved.memoryDirectory ? ['Database directory'] : []), ...(draft.memoryDatabase !== saved.memoryDatabase ? ['Default database'] : []), ...(draft.embeddingURL !== saved.embeddingURL ? ['Embedding ollama URL'] : []), ...(draft.embeddingModel !== saved.embeddingModel ? ['Embedding model'] : []), ...(draft.embeddingKeepAlive !== saved.embeddingKeepAlive ? ['Embedding keep-alive'] : []), ...(draft.embeddingTimeout !== saved.embeddingTimeout ? ['Embedding timeout (s)'] : []), ...(draft.embeddingAccount !== saved.embeddingAccount ? ['Embedder account'] : []), ...(draft.embeddingContext !== saved.embeddingContext ? ['Embedding context (tokens)'] : []), ...(draft.routingKeepAlive !== saved.routingKeepAlive ? ['Auto router keep-alive'] : []),
    ...(toggles.showThinking !== savedToggles.showThinking ? ['Show thinking by default'] : []), ...(toggles.sidebarCollapsed !== savedToggles.sidebarCollapsed ? ['Sidebar collapsed by default'] : []),
    ...(toggles.privateTabAgentAccess !== savedToggles.privateTabAgentAccess ? ['Agents can read private tabs'] : []),
    ...(toggles.blockPrivatePopups !== savedToggles.blockPrivatePopups ? ['Block popups in private tabs'] : []),
  ], [toggles, savedToggles, draft.homepage, saved.homepage, draft.searchPrefix, saved.searchPrefix, draft.sidebarWidth, saved.sidebarWidth, draft.downloadFolder, saved.downloadFolder, draft.loggingLevel, saved.loggingLevel, draft.loggingFormat, saved.loggingFormat, draft.loggingFilePath, saved.loggingFilePath, draft.loggingRetentionMiB, saved.loggingRetentionMiB, draft.loggingRetentionDays, saved.loggingRetentionDays, draft.sessionMode, saved.sessionMode, draft.sessionBudget, saved.sessionBudget, draft.maxTokens, saved.maxTokens, draft.thinkingLevel, saved.thinkingLevel, draft.temperature, saved.temperature, draft.memoryDirectory, saved.memoryDirectory, draft.memoryDatabase, saved.memoryDatabase, draft.embeddingURL, saved.embeddingURL, draft.embeddingModel, saved.embeddingModel, draft.embeddingKeepAlive, saved.embeddingKeepAlive, draft.embeddingTimeout, saved.embeddingTimeout, draft.embeddingAccount, saved.embeddingAccount, draft.embeddingContext, saved.embeddingContext, draft.routingKeepAlive, saved.routingKeepAlive]);
  const sectionDirty = useMemo(() => new Set([...(Object.keys(TOGGLE_SECTION) as ToggleKey[]).filter((key) => toggles[key] !== savedToggles[key]).map((key) => TOGGLE_SECTION[key]), ...(draft.homepage !== saved.homepage || draft.searchPrefix !== saved.searchPrefix || draft.sidebarWidth !== saved.sidebarWidth || draft.downloadFolder !== saved.downloadFolder ? ['Browser'] : []), ...(draft.loggingLevel !== saved.loggingLevel || draft.loggingFormat !== saved.loggingFormat || draft.loggingFilePath !== saved.loggingFilePath || draft.loggingRetentionMiB !== saved.loggingRetentionMiB || draft.loggingRetentionDays !== saved.loggingRetentionDays ? ['Logging'] : []), ...(draft.sessionMode !== saved.sessionMode || draft.sessionBudget !== saved.sessionBudget ? ['Session'] : []), ...(draft.maxTokens !== saved.maxTokens || draft.temperature !== saved.temperature ? ['Model defaults'] : []), ...(draft.thinkingLevel !== saved.thinkingLevel ? ['Thinking'] : []), ...(draft.memoryDirectory !== saved.memoryDirectory || draft.memoryDatabase !== saved.memoryDatabase || draft.embeddingURL !== saved.embeddingURL || draft.embeddingModel !== saved.embeddingModel || draft.embeddingKeepAlive !== saved.embeddingKeepAlive || draft.embeddingTimeout !== saved.embeddingTimeout || draft.embeddingAccount !== saved.embeddingAccount || draft.embeddingContext !== saved.embeddingContext || draft.routingKeepAlive !== saved.routingKeepAlive ? ['Memory palace'] : [])]), [toggles, savedToggles, draft.homepage, saved.homepage, draft.searchPrefix, saved.searchPrefix, draft.sidebarWidth, saved.sidebarWidth, draft.downloadFolder, saved.downloadFolder, draft.loggingLevel, saved.loggingLevel, draft.loggingFormat, saved.loggingFormat, draft.loggingFilePath, saved.loggingFilePath, draft.loggingRetentionMiB, saved.loggingRetentionMiB, draft.loggingRetentionDays, saved.loggingRetentionDays, draft.sessionMode, saved.sessionMode, draft.sessionBudget, saved.sessionBudget, draft.maxTokens, saved.maxTokens, draft.thinkingLevel, saved.thinkingLevel, draft.temperature, saved.temperature, draft.memoryDirectory, saved.memoryDirectory, draft.memoryDatabase, saved.memoryDatabase, draft.embeddingURL, saved.embeddingURL, draft.embeddingModel, saved.embeddingModel, draft.embeddingKeepAlive, saved.embeddingKeepAlive, draft.embeddingTimeout, saved.embeddingTimeout, draft.embeddingAccount, saved.embeddingAccount, draft.embeddingContext, saved.embeddingContext, draft.routingKeepAlive, saved.routingKeepAlive]);
  const personChanged = personDraft !== personSaved;
  const hasUnsaved = dirty || compactionChanged || replayChanged || personChanged;
  useEffect(() => { onUnsavedChange?.(hasUnsaved); return () => onUnsavedChange?.(false); }, [hasUnsaved, onUnsavedChange]);

  const owner = useRef<PushedReadController | null>(null);
  const shown = useRef(visible); shown.current = visible;
  const dirtyRef = useRef(hasUnsaved); dirtyRef.current = hasUnsaved;
  const reset = useRef(false);
  useLayoutEffect(() => {
    const controller = createPushedReadController(client, 'config', async guard => {
      const resetting = reset.current;
      try {
        const replies = await Promise.allSettled([client.readConfig(), client.ready(), client.hostDiagnostics({ sections: ['session'] })] as const);
        guard.check();
        const [configReply, readyReply, diagnosticsReply] = replies;
        const failures = replies.filter(result => result.status === 'rejected').map(result => (result as PromiseRejectedResult).reason);
        if (configReply.status === 'fulfilled') {
          const next = configReply.value;
          // Keep the edit base and all drafts together while there are unsaved edits.
          if (!dirtyRef.current || resetting) {
            setConfig(previous => guard.isCurrent() && (!dirtyRef.current || resetting) ? next : previous);
            const nextDraft = savedDraft(next), nextReplay = replayCapacity(next), nextPerson = next.general.person_name ?? '';
            const nextCompaction = compactionDraft(next.general.context_compaction);
            const nextToggles: Toggles = { showThinking: next.general.show_thinking_by_default, sidebarCollapsed: next.general.browser_sidebar_collapsed_by_default,
              privateTabAgentAccess: next.general.agents_can_read_private_tabs ?? null, blockPrivatePopups: next.general.block_popups_in_private_tabs ?? null };
            const current = () => guard.isCurrent() && (!dirtyRef.current || resetting);
            setDraft(previous => current() ? nextDraft : previous); setSaved(previous => current() ? nextDraft : previous);
            setReplayDraft(previous => current() ? nextReplay : previous); setReplaySaved(previous => current() ? nextReplay : previous);
            setPersonDraft(previous => current() ? nextPerson : previous); setPersonSaved(previous => current() ? nextPerson : previous);
            setCompaction(previous => current() ? nextCompaction : previous); setSavedCompaction(previous => current() ? nextCompaction : previous);
            setToggles(previous => current() ? nextToggles : previous); setSavedToggles(previous => current() ? nextToggles : previous);
          }
          setError(previous => guard.isCurrent() ? null : previous);
        } else setError(previous => guard.isCurrent() ? errorText(configReply.reason) : previous);
        if (readyReply.status === 'fulfilled') {
          setPrimaryAgentID(previous => guard.isCurrent() ? readyReply.value.standing_agent_id : previous);
          setPrimaryAgentReadError(previous => guard.isCurrent() ? null : previous);
        } else setPrimaryAgentReadError(previous => guard.isCurrent() ? errorText(readyReply.reason) : previous);
        if (diagnosticsReply.status === 'fulfilled') {
          setLoggingObservation(previous => guard.isCurrent() ? diagnosticsReply.value.recent.logging : previous);
          setLoggingObservationError(previous => guard.isCurrent() ? null : previous);
        } else setLoggingObservationError(previous => guard.isCurrent() ? errorText(diagnosticsReply.reason) : previous);
        throwReadFailures(failures);
      } finally { if (resetting) reset.current = false; }
    }, { isCurrent: () => shown.current, initialRead: false });
    owner.current = controller;
    if (shown.current) void controller.refresh().catch(() => undefined);
    return () => { controller.dispose(); if (owner.current === controller) owner.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    if (visible) void owner.current?.refresh().catch(() => undefined);
    else { reset.current = false; owner.current?.invalidate(); }
  }, [visible]);
  const refresh = useCallback(async (_epoch: number, context: RecoveryContext) => {
    if (!owner.current) throw new ReadInvalidated();
    await owner.current.refresh(context);
  }, []);
  const invalidate = useCallback(() => { reset.current = false; owner.current?.invalidate(); }, []);
  usePaneRecoveryReader({ id: 'admin.general', refresh, invalidate, visible });

  const load = async () => {
    if (!owner.current) throw new ReadInvalidated();
    reset.current = true;
    await owner.current.refresh();
  };
  const save = async (retryLogging = false) => {
    if (!config || (!dirty && !replayChanged && !personChanged && !retryLogging)) return;
    const replayError = replayChanged ? dagReplayCapacityError(replayDraft) : null;
    if (replayError) { setError(replayError); return; }
    const personProblem = personChanged ? personNameProblem(personDraft) : '';
    if (personProblem) { setError(`What to call you: ${personProblem}`); return; }
    if (draft.homepage !== 'gormlin://home' && !/^https:\/\/[^\s/$.?#].[^\s]*$/i.test(draft.homepage)) { setError('Homepage must be gormlin://home or an absolute https URL.'); return; }
    if (draft.sidebarWidth.trim() === '' || !Number.isInteger(Number(draft.sidebarWidth)) || Number(draft.sidebarWidth) < 180 || Number(draft.sidebarWidth) > 360) { setError('Sidebar width must be a whole number from 180 to 360 pixels.'); return; }
    if (draft.loggingRetentionMiB.trim() === '' || !Number.isInteger(Number(draft.loggingRetentionMiB)) || Number(draft.loggingRetentionMiB) < 1 || Number(draft.loggingRetentionMiB) > 65536) { setError('Log retention budget must be a whole number from 1 to 65536 MiB.'); return; }
    if (draft.composerHistory.trim() === '' || !Number.isInteger(Number(draft.composerHistory)) || Number(draft.composerHistory) < 1 || Number(draft.composerHistory) > 65536) { setError('Message history must be a whole number from 1 to 65536.'); return; }
    if (draft.loggingRetentionDays.trim() === '' || !Number.isInteger(Number(draft.loggingRetentionDays)) || Number(draft.loggingRetentionDays) < 1 || Number(draft.loggingRetentionDays) > 3650) { setError('Keep logs for must be a whole number of days from 1 to 3650.'); return; }
    if (draft.maxTokens.trim() === '' || !Number.isSafeInteger(Number(draft.maxTokens)) || Number(draft.maxTokens) < 1 || Number(draft.maxTokens) > 1000000) { setError('Max tokens must be a whole number from 1 to 1000000.'); return; }
    if (draft.sessionBudget.trim() !== '' && (!Number.isSafeInteger(Number(draft.sessionBudget)) || Number(draft.sessionBudget) < 1 || Number(draft.sessionBudget) > 1000000000000)) { setError('Session token budget must be empty (off) or a whole number of tokens from 1 to 1000000000000.'); return; }
    if (draft.thinkingLevel.trim() === '') { setError('Default thinking level must be provider_default, a listed level, or a native effort token.'); return; }
    if (draft.temperature.trim() === '' || !Number.isFinite(Number(draft.temperature)) || Number(draft.temperature) < 0 || Number(draft.temperature) > 2) { setError('Temperature must be a number from 0 to 2.'); return; }
    if (!/^https?:\/\/[^\s/$.?#].[^\s]*$/i.test(draft.embeddingURL)) { setError('Embedding Ollama URL must be an absolute http or https URL.'); return; }
    if (draft.embeddingModel.trim() === '') { setError('Embedding model must not be empty.'); return; }
    const contextProblem = embedderDraftProblem(embedderOptions, { account: draft.embeddingAccount, model: draft.embeddingModel, context: draft.embeddingContext }); if (contextProblem) { setError(contextProblem); return; } const timeoutProblem = embeddingTimeoutProblem(draft.embeddingTimeout); if (timeoutProblem !== null) { setError(timeoutProblem); return; }
    const policy = compactionChanged && compaction ? compactionPolicy(compaction) : null;
    if (typeof policy === 'string') { setError(policy); return; }
    setBusy(true); setError(null);
    try {
      const patch = {
        ...(replayDraft.totalMiB !== replaySaved.totalMiB ? { dag_replay_total_bytes: Number(replayDraft.totalMiB) * MIB } : {}),
        ...(replayDraft.records !== replaySaved.records ? { dag_replay_max_records: Number(replayDraft.records) } : {}),
        ...(replayDraft.perRunMiB !== replaySaved.perRunMiB ? { dag_replay_per_run_bytes: Number(replayDraft.perRunMiB) * MIB } : {}),
        ...(policy ? { context_compaction: policy } : {}),
        ...(personChanged ? { person_name: normalizePersonName(personDraft) } : {}),
        ...(draft.homepage !== saved.homepage ? { browser_homepage: draft.homepage } : {}),
        ...(draft.searchPrefix !== saved.searchPrefix ? { browser_search_url_prefix: draft.searchPrefix } : {}),
        ...(draft.sidebarWidth !== saved.sidebarWidth ? { browser_sidebar_width: Number(draft.sidebarWidth) } : {}),
        ...(draft.downloadFolder !== saved.downloadFolder ? { browser_download_directory: draft.downloadFolder.trim() } : {}),
        ...(draft.loggingLevel !== saved.loggingLevel ? { logging_level: draft.loggingLevel } : {}),
        ...(retryLogging || draft.loggingFormat !== saved.loggingFormat ? { logging_format: draft.loggingFormat } : {}),
        ...(retryLogging || draft.loggingFilePath !== saved.loggingFilePath ? { logging_file_path: draft.loggingFilePath } : {}),
        ...(retryLogging || draft.loggingRetentionMiB !== saved.loggingRetentionMiB ? { logging_retention_budget_bytes: Number(draft.loggingRetentionMiB) * MIB } : {}),
        ...(retryLogging || draft.loggingRetentionDays !== saved.loggingRetentionDays ? { logging_retention_days: Number(draft.loggingRetentionDays) } : {}),
        ...(draft.composerHistory !== saved.composerHistory ? { composer_history_entries: Number(draft.composerHistory) } : {}),
        ...(draft.sessionMode !== saved.sessionMode ? { session_mode: draft.sessionMode } : {}),
        ...(draft.sessionBudget !== saved.sessionBudget ? { session_budget_tokens: draft.sessionBudget.trim() === '' ? 0 : Number(draft.sessionBudget) } : {}),
        ...(draft.maxTokens !== saved.maxTokens ? { max_tokens: Number(draft.maxTokens) } : {}),
        ...(draft.thinkingLevel !== saved.thinkingLevel ? { thinking_level: draft.thinkingLevel } : {}),
        ...(draft.temperature !== saved.temperature ? { temperature: Number(draft.temperature) } : {}),
        ...(draft.memoryDirectory !== saved.memoryDirectory ? { memory_database_directory: draft.memoryDirectory } : {}),
        ...(draft.memoryDatabase !== saved.memoryDatabase ? { memory_default_database: draft.memoryDatabase } : {}),
        ...(draft.embeddingURL !== saved.embeddingURL ? { memory_embedding_ollama_url: draft.embeddingURL } : {}),
        ...(draft.embeddingModel !== saved.embeddingModel ? { memory_embedding_model: draft.embeddingModel } : {}),
        ...(draft.embeddingKeepAlive !== saved.embeddingKeepAlive ? { memory_embedding_keep_alive: draft.embeddingKeepAlive } : {}),
        ...(draft.embeddingTimeout !== saved.embeddingTimeout ? { memory_embedding_timeout: Number(draft.embeddingTimeout) } : {}), ...(draft.embeddingAccount !== saved.embeddingAccount ? { memory_embedding_account_id: draft.embeddingAccount } : {}), ...(draft.embeddingContext !== saved.embeddingContext ? { memory_embedding_context_tokens: draft.embeddingContext === '' ? 0 : Number(draft.embeddingContext) } : {}),
        ...(draft.routingKeepAlive !== saved.routingKeepAlive ? { routing_decision_keep_alive: draft.routingKeepAlive } : {}),
        ...(toggles.showThinking !== null && toggleDirty('showThinking') ? { show_thinking_by_default: toggles.showThinking } : {}),
        ...(toggles.sidebarCollapsed !== null && toggleDirty('sidebarCollapsed') ? { browser_sidebar_collapsed_by_default: toggles.sidebarCollapsed } : {}),
        ...(toggles.privateTabAgentAccess !== null && toggleDirty('privateTabAgentAccess') ? { agents_can_read_private_tabs: toggles.privateTabAgentAccess } : {}),
        ...(toggles.blockPrivatePopups !== null && toggleDirty('blockPrivatePopups') ? { block_popups_in_private_tabs: toggles.blockPrivatePopups } : {}),
      };
      const receipt = await client.applyConfig({ patch: { general: patch } });
      if (receipt.outcome !== 'applied') { setError((receipt.message || receipt.outcome)); return; }
      setStatus('General settings saved.');
      try { await load(); } catch (cause) { setError(`Settings were saved, but readback failed: ${errorText(cause)}`); return; }
      void refreshDisplayDefaults(client, 'admin_general_apply');
      if (receipt.consumer_errors.length > 0) setError(receipt.consumer_errors.join('; '));
    } catch (cause) { setError(errorText(cause)); }
    finally { setBusy(false); }
  };

  return <section className="generalPanel" aria-labelledby="admin-general-heading">
    <header className="generalPanel__header"><h2 id="admin-general-heading">General</h2><p>Defaults every agent inherits unless it overrides them.</p>{headerAction}</header>
    {error && <p className="generalPanel__capability" role="alert"><strong>Settings need attention.</strong> {error}</p>}
    {status && !error && <p className="generalPanel__srOnly" role="status">{status}</p>}
    <PersonNameFields draft={personDraft} saved={personSaved} disabled={busy || !config} onChange={(next) => { setPersonDraft(next); setStatus(null); }} />
    {sections.map((section) => <section className="generalPanel__section" key={section.title} aria-labelledby={`general-section-${section.title.toLowerCase().replace(/\s+/g, '-')}`}>
      <div className="generalPanel__sectionHead"><h3 id={`general-section-${section.title.toLowerCase().replace(/\s+/g, '-')}`}>{section.title}{sectionDirty.has(section.title) && <span className="generalPanel__sectionBadge">Unsaved</span>}</h3><span>{section.description}</span></div>
      <div className="generalPanel__grid">{section.fields.map((field) => field.label === 'Primary agent ID' ? <ObservedField key={field.label} field={field} section={section.title} value={primaryAgentID} help={primaryAgentID ? 'ID of the agent treated as the primary at boot.' : ''} /> : field.supported && field.draftKey ? <div className={`generalPanel__field${draft[field.draftKey] !== saved[field.draftKey] ? ' generalPanel__field--dirty' : ''}`} style={{ gridColumn: `span ${field.span}` }} key={field.label}><label className="generalPanel__label" htmlFor={fieldID(section.title, field.label)}>{field.label}<span className="generalPanel__dirty" aria-label="Unsaved change" /></label>{field.kind === 'select' ? <><select id={fieldID(section.title, field.label)} className="generalPanel__control" value={field.draftKey === 'thinkingLevel' && config !== null && !field.options?.includes(draft.thinkingLevel) ? OTHER_THINKING : draft[field.draftKey]} onChange={(event) => { setDraft({ ...draft, [field.draftKey as keyof Draft]: event.target.value === OTHER_THINKING ? '' : event.target.value }); setStatus(null); }} disabled={busy}>{field.options?.map((option) => <option key={option} value={option}>{optionLabel(option)}</option>)}{field.draftKey === 'thinkingLevel' && <option value={OTHER_THINKING}>Other (native token)…</option>}</select><span className="generalPanel__options">{(field.options ?? []).map(optionLabel).join(', ')}</span>{field.draftKey === 'thinkingLevel' && config !== null && !field.options?.includes(draft.thinkingLevel) && <input className="generalPanel__control" aria-label="Native thinking token" placeholder="native effort token" value={draft.thinkingLevel} onChange={(event) => { setDraft({ ...draft, thinkingLevel: event.target.value }); setStatus(null); }} disabled={busy} maxLength={128} />}</> : <input id={fieldID(section.title, field.label)} type={field.draftKey === 'maxTokens' || field.draftKey === 'temperature' || field.draftKey === 'sidebarWidth' || field.draftKey === 'loggingRetentionMiB' || field.draftKey === 'loggingRetentionDays' || field.draftKey === 'composerHistory' ? 'number' : 'text'} min={field.draftKey === 'maxTokens' ? 1 : field.draftKey === 'temperature' ? 0 : field.draftKey === 'sidebarWidth' ? 180 : field.draftKey === 'loggingRetentionMiB' || field.draftKey === 'loggingRetentionDays' ? 1 : undefined} max={field.draftKey === 'maxTokens' ? 1000000 : field.draftKey === 'temperature' ? 2 : field.draftKey === 'sidebarWidth' ? 360 : field.draftKey === 'loggingRetentionMiB' ? 65536 : field.draftKey === 'loggingRetentionDays' ? 3650 : undefined} step={field.draftKey === 'maxTokens' ? 1 : field.draftKey === 'temperature' ? 0.1 : field.draftKey === 'sidebarWidth' || field.draftKey === 'loggingRetentionMiB' || field.draftKey === 'loggingRetentionDays' ? 1 : undefined} className={`generalPanel__control${field.mono ? ' generalPanel__control--mono' : ''}`} placeholder={field.draftKey === 'downloadFolder' ? (config?.general.browser_download_default_directory || 'Your Downloads folder') : undefined} value={draft[field.draftKey]} onChange={(event) => { setDraft({ ...draft, [field.draftKey as keyof Draft]: event.target.value }); setStatus(null); }} disabled={busy} />}<span className="generalPanel__help" title={field.detail}>{field.help}</span></div> : <UnavailableField key={field.label} field={field} section={section.title} />)}{section.toggles?.map((toggle) => {
        const key = toggle.key;
        return key ? <ConfigToggle key={key} toggle={toggle} value={toggles[key]} dirty={toggleDirty(key)} busy={busy || !config}
          onChange={(value) => { setToggles((current) => ({ ...current, [key]: value })); setStatus(null); }} />
          : <UnavailableToggle key={toggle.label} toggle={toggle} />;
      })}</div>
      {section.title === 'Memory palace' && <><EmbedderPicker client={client} disabled={busy || !config} choice={{ account: draft.embeddingAccount, model: draft.embeddingModel, context: draft.embeddingContext }} saved={{ account: saved.embeddingAccount, model: saved.embeddingModel, context: saved.embeddingContext }} onOptions={setEmbedderOptions} onChange={(next) => { setDraft((current) => ({ ...current, embeddingAccount: next.account, embeddingModel: next.model, embeddingContext: next.context })); setStatus(null); }} />{saved.embeddingAccount === '' && <OllamaSetupPanel setup={ollama} />}</>}
      {section.title === 'Browser' && <DefaultBrowserRow client={client} />}
      {/* Reading log retention, and failing to, are the host's own work: nothing is drawn until it is known. */}
      {section.title === 'Logging' && loggingObservation && <div className={`generalPanel__loggingState${loggingObservation.consumer_error || loggingObservation.runtime_error || loggingObservation.retention_error || loggingObservation.evidence_loss ? ' generalPanel__loggingState--error' : ''}`} role={loggingObservation.consumer_error || loggingObservation.runtime_error || loggingObservation.retention_error || loggingObservation.evidence_loss ? 'alert' : 'status'}>
        {loggingObservation.consumer_error && <p><strong>Saved logging settings could not be applied.</strong> {loggingObservation.consumer_error}</p>}
        {loggingObservation.runtime_error && <p><strong>The log writer reported an error.</strong> {loggingObservation.runtime_error}</p>}
        <p>{loggingObservation.consumer_error ? 'Logging continues with' : 'Writing diagnostics as'} <strong>{loggingObservation.observed_format}</strong> at <span className="generalPanel__loggingPath">{loggingObservation.observed_path}</span>.</p>
        <p>{retentionText(loggingObservation)}</p>
        {(loggingObservation.consumer_error || loggingObservation.runtime_error) && <div className="generalPanel__loggingRecovery"><button type="button" disabled={busy || hasUnsaved} onClick={() => void save(true)}>Retry saved logging settings</button>{hasUnsaved && <span>Save or discard your edits before retrying the saved settings.</span>}</div>}
      </div>}
    </section>)}
    <DAGReplayCapacityFields draft={replayDraft} saved={replaySaved} disabled={busy || !config} onChange={(next) => { setReplayDraft(next); setStatus(null); }} />
    {displayControls}
    <TextSizeFields />
    {compaction && savedCompaction && <ContextCompactionFields draft={compaction} saved={savedCompaction} disabled={busy} unsavedBadge={compactionChanged} onChange={setCompaction} />}
    <footer className="generalPanel__footer"><span className={hasUnsaved ? 'generalPanel__footerDot generalPanel__footerDot--dirty' : 'generalPanel__footerDot'} aria-hidden="true" /><span className="generalPanel__footerText">{hasUnsaved ? `${dirtyFields.length + (compactionChanged ? 1 : 0) + (replayChanged ? 1 : 0) + (personChanged ? 1 : 0)} unsaved changes · ${[...(personChanged ? ['What to call you'] : []), ...dirtyFields, ...(compactionChanged ? ['Context compaction'] : []), ...(replayChanged ? ['DAG action history'] : [])].join(', ')}` : config ? 'All changes saved' : 'Configuration not loaded.'}</span><span className="generalPanel__footerNote" title={config ? `Configuration revision ${config.revision}` : undefined} /><button type="button" onClick={() => { setDraft(saved); setToggles(savedToggles); setCompaction(savedCompaction); setReplayDraft(replaySaved); setPersonDraft(personSaved); setStatus('Draft discarded.'); setError(null); }} disabled={busy || !hasUnsaved}>Discard</button><button type="button" onClick={() => void save()} disabled={busy || !hasUnsaved}>Save changes</button></footer>
  </section>;
}
export default GeneralPanel;
