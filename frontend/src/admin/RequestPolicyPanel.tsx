import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { createPushedReadController } from '../bridge/stateTopic';
import type { HostClient } from '../bridge/client';
import type { ConfigView, MoneyLimitRule, RequestLimitRule, RequestPolicySummary, RequestTarget, TimeLimitRule } from '../bridge/configClient';
import { requestLimitScopeKey } from '../bridge/configClient';
import { TimePolicyPanel } from './TimePolicyPanel';
import { MoneyPolicyPanel } from './MoneyPolicyPanel';
import { refreshRequestPolicyInventories } from './refreshRequestPolicyInventories';
import { adminErrorText } from './adminErrorText';
import { requestTargetChoice, requestTargetScope } from './requestTargetWords';
import { subscribeProviderModelInvalidation } from '../bridge/providerModelInvalidationEvents';
import { CeilingPeriodField, MeasuredPeriod, periodField } from './CeilingPeriodField';
import { repeatsText } from '../control-plane/ceilingPeriod';
import './requestPolicy.css';

interface Draft { policyId: string; enabled: boolean; requestLimit: string; windowStart: string; windowEnd: string; period: string }
const utcWindowDefaults = (): Pick<Draft, 'windowStart' | 'windowEnd'> => {
  const now = new Date(); const start = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()));
  return { windowStart: inputDate(start.toISOString()), windowEnd: inputDate(new Date(start.valueOf() + 24 * 60 * 60 * 1000).toISOString()) };
};
const emptyDraft = (): Draft => ({ policyId: crypto.randomUUID(), enabled: false, requestLimit: '', ...utcWindowDefaults(), period: '' });
const sameScope = (a: RequestTarget['scope'], b: RequestTarget['scope']) =>
  requestLimitScopeKey(a) === requestLimitScopeKey(b);
const ruleFor = (config: ConfigView, target: RequestTarget): RequestLimitRule | undefined =>
	config.rules.find((item) => sameScope(item.scope, target.scope));
const timeRulesFor = (config: ConfigView, target: RequestTarget): readonly TimeLimitRule[] =>
  config.time_rules.filter((item) => sameScope(item.scope, target.scope));
const moneyRulesFor = (config: ConfigView, target: RequestTarget): readonly MoneyLimitRule[] =>
  config.money_rules.filter((item) => sameScope(item.scope, target.scope));
const inputDate = (value: string): string => {
  if (!value) return '';
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? '' : date.toISOString().slice(0, 19);
};
const utcDate = (value: string): string | null => {
  if (!value) return null;
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2})(?::(\d{2}))?$/.exec(value);
  if (!match) return null;
  const date = new Date(`${match[1]}:${match[2] ?? '00'}Z`);
  return Number.isNaN(date.valueOf()) ? null : date.toISOString();
};
const draftFor = (rule: RequestLimitRule | undefined): Draft => rule ? {
  policyId: rule.policy_id, enabled: rule.enabled, requestLimit: String(rule.request_limit), windowStart: inputDate(rule.window_start), windowEnd: inputDate(rule.window_end), period: rule.period ?? '',
} : emptyDraft();
const errorText = (error: unknown): string => adminErrorText(error, 'The request-policy host reply was unavailable.');
const policyReadCause = (error: unknown): string => {
  const row = typeof error === 'object' && error !== null ? error as { readonly code?: unknown; readonly message?: unknown } : {};
  if (typeof row.code === 'string' && /^[A-Za-z0-9_-]{1,96}$/.test(row.code)) return row.code;
  if (typeof row.message === 'string' && row.message.startsWith('Malformed')) return 'malformed_reply';
  return 'unavailable';
};
const reportPolicyReadFailure = (client: HostClient, event: string, stage: string, revision: number, cause: string, failureMessage: string, count?: number, routeCauses?: readonly string[]) => {
  void client.uiEvent({ level: 'warn', event, surface: 'admin', cause, fields: {
    stage, configuration_revision: revision, failure_message: failureMessage,
    ...(count === undefined ? {} : { failure_count: count }),
    ...(routeCauses && routeCauses.length > 0 ? { route_causes: routeCauses.slice(0, 8).join(' ') } : {}),
  } }).catch(() => undefined);
};

export interface RequestPolicyPanelProps { readonly client: HostClient }

type CeilingUnit = 'requests' | 'elapsed' | 'money';
const UNIT_WORDS: Readonly<Record<CeilingUnit, string>> = { requests: 'Requests', elapsed: 'Elapsed time', money: 'Estimated API cost' };
// The units a lane's ceilings come in: a local lane only exhausts time; a subscription is counted in requests;
// a lane the host reports as priced per token (metered, and Ollama's cloud plan) also takes an estimated-cost
// ceiling, so Ollama's cloud offers both.
const unitsForLane = (target: RequestTarget | undefined): readonly CeilingUnit[] => {
  const intendedClass = target?.scope.intended_class;
  if (intendedClass === 'local') return ['elapsed'];
  const units: CeilingUnit[] = intendedClass === 'metered-api' ? [] : ['requests'];
  if (target?.priced_per_token) units.push('money');
  return units.length > 0 ? units : ['requests'];
};

export function RequestPolicyPanel({ client }: RequestPolicyPanelProps) {
  const [config, setConfig] = useState<ConfigView | null>(null);
  const [targets, setTargets] = useState<readonly RequestTarget[]>([]);
  const [selectedId, setSelectedId] = useState('');
  const [selectedIdentity, setSelectedIdentity] = useState<RequestTarget | null>(null);
  const [draft, setDraft] = useState<Draft>(() => emptyDraft());
  const [savedDraft, setSavedDraft] = useState<Draft>(() => emptyDraft());
  const [summary, setSummary] = useState<RequestPolicySummary | null>(null);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  // What the reads found stays until a fresh read replaces it: the last model
  // refresh's per-route issues, and the last configuration/target read's gaps.
  // Choosing a target or editing the draft clears only the per-target error.
  const [inventoryIssues, setInventoryIssues] = useState<readonly string[]>([]);
  const [readNotes, setReadNotes] = useState<readonly string[]>([]);
  const loadNotes = [...inventoryIssues, ...readNotes];

  const target = useMemo(() => targets.find((item) => requestLimitScopeKey(item.scope) === selectedId), [targets, selectedId]);
  const binding = target;
  const units = unitsForLane(binding);
  const [chosenUnit, setChosenUnit] = useState<CeilingUnit | null>(null);
  const rule = useMemo(() => target && config ? ruleFor(config, target) : undefined, [target, config]);
  const timeRules = useMemo(() => target && config ? timeRulesFor(config, target) : [], [target, config]);
  const moneyRules = useMemo(() => target && config ? moneyRulesFor(config, target) : [], [target, config]);
  // A lane with two units opens on the one it has a saved ceiling in, cost when only that is saved.
  const limitKind: CeilingUnit = chosenUnit && units.includes(chosenUnit) ? chosenUnit
    : units.includes('money') && moneyRules.length > 0 && !rule ? 'money' : units[0];
  const dirty = JSON.stringify(draft) !== JSON.stringify(savedDraft);

  const loadConfig = useCallback(async (preserveDraft: boolean, refreshInventories = false, forceInventories = false) => {
    setBusy(true); setError(null);
    try {
      const next = await client.readConfig();
      let current = next;
      if (refreshInventories) setStatus('Refreshing model inventory through the current provider routes…');
      let notes: readonly string[] = [];
      let inventoryNotes: readonly string[] = [];
      let inventoryNotices: readonly string[] = [];
      let inventoryCauses: readonly string[] = [];
      if (refreshInventories) {
        try {
          const refreshed = await refreshRequestPolicyInventories(client, next, forceInventories);
          inventoryNotes = refreshed.issues;
          inventoryNotices = refreshed.notices;
          inventoryCauses = refreshed.causes;
        } catch (reason) {
          inventoryNotes = [`Current model inventory could not be refreshed: ${errorText(reason)}`];
          inventoryCauses = [`refresh:${policyReadCause(reason)}:`];
        }
        setInventoryIssues(inventoryNotes);
      }
      let rows: readonly RequestTarget[] = [];
      try {
        const projected = await client.readRequestTargets();
        if (projected.config_revision !== current.revision) current = await client.readConfig();
        rows = projected.targets;
        if (projected.completeness !== 'complete') notes = [...notes, projected.reason || 'Current request targets are incomplete.'];
      } catch (reason) {
        const message = `Current request targets could not be read: ${errorText(reason)}`;
        notes = [...notes, message];
        reportPolicyReadFailure(client, 'request_policy.targets.read_failed', 'target_projection', current.revision,
          policyReadCause(reason), 'Current route/model targets could not be read or parsed.');
      }
      if (inventoryNotes.length > 0) reportPolicyReadFailure(client, 'request_policy.inventory.refresh_partial', 'route_inventory', current.revision,
        'inventory_unavailable', 'One or more current route inventories were unavailable or incomplete.', inventoryNotes.length, inventoryCauses);
      setConfig(current);
      setTargets(rows);
      const priorIdentity = selectedIdentity ?? targets.find((item) => requestLimitScopeKey(item.scope) === selectedId) ?? null;
      const nextId = selectedId || (rows[0] ? requestLimitScopeKey(rows[0].scope) : '');
      setSelectedId(nextId);
      const nextTarget = rows.find((item) => requestLimitScopeKey(item.scope) === nextId);
      const retainedIdentity = nextTarget ?? (nextId === selectedId ? priorIdentity : null);
      if (retainedIdentity) setSelectedIdentity(retainedIdentity);
      const nextRule = retainedIdentity ? ruleFor(current, retainedIdentity) : undefined;
      if (!preserveDraft && retainedIdentity) { const nextDraft = draftFor(nextRule); setDraft(nextDraft); setSavedDraft(nextDraft); }
      setReadNotes(notes);
      // Only a read of the models has said something here. The read after every save keeps its "Saved."
      if (refreshInventories) setStatus(inventoryNotices.length > 0 ? inventoryNotices.join(' ') : null);
    } catch (reason) { setReadNotes([errorText(reason)]); }
    finally { setBusy(false); }
  }, [client, selectedId, selectedIdentity, targets]);

  useEffect(() => { void loadConfig(false, true); }, [client]);
  useEffect(() => subscribeProviderModelInvalidation(() => { void loadConfig(false, true); }), [loadConfig]);
  // Another surface applied a config revision: re-read it, keeping an unsaved edit (the first read is the effect above).
  useEffect(() => createPushedReadController(client, 'config', () => loadConfig(dirty), { initialRead: false, minGapMs: 1000 }).dispose, [client, loadConfig, dirty]);

  const selectBinding = (id: string) => {
    setSelectedId(id); setSummary(null); setStatus(null); setError(null); setChosenUnit(null);
    const nextTarget = targets.find((item) => requestLimitScopeKey(item.scope) === id);
    setSelectedIdentity(nextTarget ?? null);
    const nextRule = nextTarget && config ? ruleFor(config, nextTarget) : undefined;
    const nextDraft = draftFor(nextRule); setDraft(nextDraft); setSavedDraft(nextDraft);
  };
  const update = (patch: Partial<Draft>) => { setDraft((previous) => ({ ...previous, ...patch })); setSummary(null); setStatus(null); };
  const refreshSummary = async () => {
    if (!binding) return;
    const start = utcDate(draft.windowStart); const end = utcDate(draft.windowEnd);
    if (!start || !end) { setError('Enter an explicit UTC start and end before refreshing counts.'); return; }
    if (new Date(end).valueOf() <= new Date(start).valueOf()) { setError('The UTC end must be after the UTC start.'); return; }
    setBusy(true); setError(null);
    try { setSummary(await client.policySummary({ scope: rule?.scope ?? binding.scope, window_start: start, window_end: end, ...periodField(draft.period) })); setStatus('Observed policy counts refreshed.'); }
    catch (reason) { setError(errorText(reason)); setSummary(null); }
    finally { setBusy(false); }
  };
  const save = async () => {
    if (!config || !binding) { setError('Choose a route and model before saving a request limit.'); return; }
    const limit = Number(draft.requestLimit); const start = utcDate(draft.windowStart); const end = utcDate(draft.windowEnd);
    if (draft.requestLimit.trim() === '' || !Number.isSafeInteger(limit) || limit < 0) { setError('Enter a whole-number request limit of zero or more.'); return; }
    if (!start || !end || new Date(end).valueOf() <= new Date(start).valueOf()) { setError('Enter an explicit UTC period with end after start.'); return; }
    setBusy(true); setError(null);
    try {
      const receipt = await client.applyConfig({ patch: { request_limit: { policy_id: draft.policyId, scope: rule?.scope ?? binding.scope, enabled: draft.enabled, request_limit: limit, window_start: start, window_end: end, ...periodField(draft.period) } } });
      if (receipt.outcome !== 'applied') { setError((receipt.message || receipt.outcome)); setStatus('Your draft is still here.'); return; }
      const consumerMessage = receipt.consumer_errors.length > 0 ? receipt.consumer_errors.join('; ') : '';
      await loadConfig(false);
      setStatus('Saved.');
      if (consumerMessage) setError(`Saved setting is authoritative, but a consumer reported: ${consumerMessage}`);
    } catch (reason) { setError(errorText(reason)); }
    finally { setBusy(false); }
  };

  return <section className="requestPolicy" aria-label="Policy limits administration">
    <header className="requestPolicy__header"><div><h2>Policy limits</h2><p>Set a limit for this route and model.</p></div><div className="requestPolicy__revision">{config ? 'Saved' : 'Configuration not loaded'}</div></header>
    {loadNotes.length > 0 && <div className="requestPolicy__error" role="alert">{loadNotes.map((note, index) => <div key={index}><CodedMessage text={note} /></div>)}</div>}
    {error && <div className="requestPolicy__error" role="alert"><CodedMessage text={error} /></div>}
    {status && <div className="requestPolicy__status" role="status">{status}</div>}
    {!config ? <p className="requestPolicy__muted">{busy ? 'Reading saved configuration…' : 'No configuration readback yet.'}</p> : <>
      <label className="requestPolicy__field"><span>Route and model</span><select value={selectedId} onChange={(event) => selectBinding(event.target.value)} disabled={busy || targets.length === 0}>
        {!target && selectedIdentity && <option value={selectedId} disabled>Unavailable · {requestTargetChoice(selectedIdentity)}</option>}
        {targets.map((item) => <option key={requestLimitScopeKey(item.scope)} value={requestLimitScopeKey(item.scope)}>{requestTargetChoice(item)}{item.current_observed ? '' : ' · saved, inventory not observed'}</option>)}
      </select></label>
      {binding && <p className="requestPolicy__scope">{requestTargetScope(binding)}</p>}
      <label className="requestPolicy__field"><span>Ceiling unit</span><select value={limitKind} onChange={(event) => setChosenUnit(event.target.value as CeilingUnit)} disabled={busy || units.length < 2}>
        {units.map((unit) => <option key={unit} value={unit}>{UNIT_WORDS[unit]}</option>)}
      </select></label>
      {limitKind === 'elapsed' ? binding ? <TimePolicyPanel client={client} config={config} target={binding} rules={timeRules}
        reload={() => loadConfig(false)} onError={setError} onStatus={setStatus} /> : <>
        {!selectedIdentity && <p className="requestPolicy__muted">Choose a current route and model before editing an elapsed-time ceiling.</p>}
      </> : limitKind === 'money' ? binding ? <MoneyPolicyPanel client={client} config={config} target={binding} rules={moneyRules}
        reload={() => loadConfig(false)} onError={setError} onStatus={setStatus} /> : <>
        {!selectedIdentity && <p className="requestPolicy__muted">Choose a current route and model before editing an estimated-money ceiling.</p>}
      </> : <>
      {binding && !rule && <p className="requestPolicy__muted">This route and model has no saved limit yet. Set the limit and period, then save it.</p>}
      <>
        <div className="requestPolicy__form">
          <label className="requestPolicy__field requestPolicy__check"><input type="checkbox" checked={draft.enabled} onChange={(event) => update({ enabled: event.target.checked })} disabled={busy || !binding} /> Enabled</label>
          <label className="requestPolicy__field" title="Counts include tool follow-up requests. A send whose outcome is uncertain stays counted."><span>Request limit</span><input type="number" min="0" step="1" value={draft.requestLimit} onChange={(event) => update({ requestLimit: event.target.value })} disabled={busy || !binding} /></label>
          <label className="requestPolicy__field"><span>UTC start</span><input type="datetime-local" step="1" value={draft.windowStart} onChange={(event) => update({ windowStart: event.target.value })} disabled={busy || !binding} /></label>
          <label className="requestPolicy__field"><span>UTC end</span><input type="datetime-local" step="1" value={draft.windowEnd} onChange={(event) => update({ windowEnd: event.target.value })} disabled={busy || !binding} /></label>
          <CeilingPeriodField value={draft.period} onChange={(period) => update({ period })} disabled={busy || !binding} />
        </div>
        <div className="requestPolicy__actions"><button type="button" onClick={() => void save()} disabled={busy || !binding || !dirty}>Save request limit</button><button type="button" onClick={() => void loadConfig(dirty)} disabled={busy}>Refresh saved configuration</button><button type="button" onClick={() => void loadConfig(dirty, true, true)} disabled={busy}>Refresh models</button><button type="button" onClick={() => void refreshSummary()} disabled={busy || !binding}>Refresh counts</button></div>
        <p className="requestPolicy__muted">New sends use the saved setting; no limit applies outside this window.</p>
        {dirty && rule && <p className="requestPolicy__saved">Saved setting: {rule.enabled ? 'enabled' : 'disabled'}, limit {rule.request_limit}, {repeatsText(rule.period)}, {inputDate(rule.window_start).replace('T', ' ')} UTC to {inputDate(rule.window_end).replace('T', ' ')} UTC.</p>}
        {summary && <div className="requestPolicy__counts"><h3>Observed count detail</h3><dl>{[['Occupied', summary.occupied], ['Possible effect', summary.possible_effect], ['Reserved', summary.reserved], ['Held', summary.held], ['Released', summary.released], ['Unknown', 'not reported']].map(([label, value]) => <div key={String(label)}><dt>{label}</dt><dd>{String(value)}</dd></div>)}<MeasuredPeriod summary={summary} /></dl><p>UTC {summary.window_start} to {summary.window_end} · as of {summary.as_of}{summary.completeness === 'complete' ? '' : ' · incomplete'}{summary.reason ? ` · ${summary.reason}` : ''}</p></div>}
      </>
      </>}
    </>}
  </section>;
}

export default RequestPolicyPanel;
