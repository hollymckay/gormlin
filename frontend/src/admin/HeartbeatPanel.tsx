import { CodedMessage } from '../shell/CodedMessage';
import { subscribePushedRead } from '../bridge/stateTopic';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { HeartbeatScheduleCreate, HeartbeatScheduleUpdate, HeartbeatSchedule, HeartbeatOccurrence, HeartbeatReleaseCommand } from '../bridge/generated/heartbeat.gen';
import { HeartbeatPauseAll } from './HeartbeatPauseAll';
import { HeartbeatDelete } from './HeartbeatDelete';
import StatusIndicator from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { canReleaseOccurrence, executionLabel } from './heartbeatExecution';
import { HeartbeatScheduleHeader, HeartbeatScheduleTiming } from './HeartbeatScheduleReadback';
import { errorCodeOf, reportConfigItemSave } from './configItemSaveEvent';
import { HeartbeatTimingFields } from './HeartbeatTimingFields';
import { NEW_TRIGGER, timingFromForm, timingKindOf, timingLabel, triggerDraftOf, triggerRules, type HeartbeatTiming, type TimingKind, type TriggerDraft } from './heartbeatTiming';
import './heartbeat.css';

type Pending = { readonly action: 'create'; readonly command: HeartbeatScheduleCreate } | { readonly action: 'update'; readonly command: HeartbeatScheduleUpdate }
  | { readonly action: 'release'; readonly command: HeartbeatReleaseCommand; readonly scheduleID: string };
const message = (v: unknown) => v instanceof Error ? v.message : v && typeof v === 'object' && 'message' in v ? String(v.message) : 'The host could not confirm the heartbeat request.';
const codeOf = (v: unknown): string | undefined => v && typeof v === 'object' && 'code' in v && typeof (v as { code?: unknown }).code === 'string' ? (v as { code: string }).code : undefined;
const definitiveCodes = new Set(['ERR-BINDING-MISSING', 'ERR-BINDING-AMBIGUOUS', 'ERR-MODEL-SELECTION-HOLD', 'ERR-CONFIG-INVALID', 'ERR-CONFIG-ITEM-MISSING', 'ERR-AGENT-DISABLED', 'ERR-AGENT-UNAVAILABLE', 'ERR-CONVERSATION-MISSING', 'ERR-STANDING-ROUTE-STALE', 'ERR-ATTACHMENT-STALE', 'ERR-GENERATION-STALE', 'ERR-PROTOCOL-UNQUALIFIED']);
const definitiveRejection = (v: unknown): boolean => { const code = codeOf(v); return code !== undefined && definitiveCodes.has(code); };
// One attempt. A failure that is not a definitive refusal leaves the outcome unknown: the caller records it so the operator's
// own Save reuses the same command id. Nothing is retried automatically.
const once = async <T,>(request: () => Promise<T>, onUnconfirmed?: () => void): Promise<T> => {
  try { return await request(); }
  catch (cause) {
    if (!definitiveRejection(cause)) onUnconfirmed?.();
    throw cause;
  }
};
const createIntentKey = (agentID: string, timing: object, prompt: string, enabled: boolean): string => JSON.stringify([agentID, timing, prompt, enabled]);
const promptText = (s: HeartbeatSchedule): string => s.prompt.blocks.map((b) => b.text ?? '').join('\n');
const savedTiming = (s: HeartbeatSchedule): HeartbeatTiming => s.trigger ? { trigger: s.trigger } : s.cron ? { cron: s.cron } : { interval_seconds: s.interval_seconds ?? 1800 };
// The host saves a cron, and a trigger's fields, as typed and compares a cron by its fields as Go's strings.Fields splits them (Unicode White_Space, so U+0085 separates and U+FEFF does not), so both sides are compared that way.
const timingKey = (t: HeartbeatTiming): string => 'trigger' in t ? `trigger:${[t.trigger.kind, t.trigger.server, t.trigger.uri, t.trigger.selector ?? '', t.trigger.min_gap_seconds, t.trigger.while_busy ?? 'drop'].join('\u001f')}` : 'cron' in t ? `cron:${t.cron.split(/[\p{White_Space}]+/u).filter(Boolean).join(' ')}` : `interval:${t.interval_seconds}`;
// An edit compares its timing draft as the form holds it (the active choice only) before timingFromForm: a tool-saved 62 seconds reads back as 1.0333… minutes, a trigger URI may end in a space, so an untouched draft is never parsed or sent.
const draftOf = (s: HeartbeatSchedule) => ({ kind: timingKindOf(s), interval: String((s.interval_seconds ?? 1800) / 60), cron: s.cron ?? '', trigger: triggerDraftOf(s) });
const draftKey = (d: ReturnType<typeof draftOf>): string => d.kind === 'trigger' ? [d.kind, d.trigger.kind, d.trigger.server, d.trigger.uri, d.trigger.selector, d.trigger.minGap, d.trigger.whileBusy].join('\u001f') : [d.kind, d.kind === 'cron' ? d.cron : d.interval].join('\u001f');
// Only the fields the operator changed, compared with the schedule this form was opened on (timing in the form's own three-way shape). A Pause all that landed meanwhile is not undone, and the saved target and provenance stay saved.
const changedScheduleFields = (s: HeartbeatSchedule, timing: HeartbeatTiming, prompt: string, enabled: boolean): HeartbeatScheduleUpdate => ({
  command_id: crypto.randomUUID(), schedule_id: s.schedule_id, ...(timingKey(timing) === timingKey(savedTiming(s)) ? {} : timing),
  ...(prompt === promptText(s) ? {} : { prompt: { blocks: [{ type: 'text' as const, text: prompt }] } }), ...(enabled === s.enabled ? {} : { enabled }) });
const updateFields = (u: HeartbeatScheduleUpdate): string => ['prompt', 'enabled', 'interval_seconds', 'cron', 'trigger'].filter((k) => k in u).join(',');
const when = (v: string) => new Date(v).toLocaleString();
const causeText = (cause: string | undefined): string => cause && cause !== 'failed' ? cause.replace(/_/g, ' ') : '';
const occurrenceLabel = (o: HeartbeatOccurrence): string => {
  if (o.resolution !== 'completed' && o.resolution !== 'operator_released' && o.execution?.reason === 'process_restart_before_run') return executionLabel(o) ?? 'Held';
  const cause = causeText(o.hold_reason);
  switch (o.resolution) {
    case 'completed': return 'Completed';
    case 'operator_released': return 'Released by operator';
    case 'failed': return cause ? `Failed — ${cause}` : 'Failed';
    case 'cancelled': return cause ? `Cancelled — ${cause}` : 'Cancelled';
    case 'interrupted': return cause ? `Interrupted — ${cause}` : 'Interrupted';
    case 'held': return cause ? `Held — ${cause}` : 'Held';
    default: return executionLabel(o) ?? (o.state === 'enrolled' ? 'Awaiting execution observation' : o.state === 'pending' ? 'Pending admission' : 'Held');
  }
};
const BAD_RUN_WORDS: Readonly<Record<string, string>> = { failed: 'failed', interrupted: 'was interrupted', held: 'was held' };
// The host keeps the last bad run until a run completes or that run is released, also while a newer run is queued or running.
const badRunText = (s: HeartbeatSchedule): string => s.bad_run
  ? `The last bad run ${BAD_RUN_WORDS[s.bad_run.resolution] ?? 'did not finish'}: ${s.bad_run.reason.replace(/_/g, ' ')}` : '';

export function HeartbeatPanel({ client, agentID }: { readonly client: HostClient; readonly agentID: string; readonly topology: import('./providerTopologyObservation').ProviderTopologyObservation }) {
  const [schedules, setSchedules] = useState<readonly HeartbeatSchedule[] | null>(null);
  const [history, setHistory] = useState<Record<string, { occurrences: readonly HeartbeatOccurrence[]; hasMore: boolean }>>({});
  const [interval, setIntervalMinutes] = useState('30');
  const [timingKind, setTimingKind] = useState<TimingKind>('interval');
  const [cronExpr, setCronExpr] = useState('');
  const [trigger, setTrigger] = useState<TriggerDraft>(NEW_TRIGGER);
  const [prompt, setPrompt] = useState('');
  const [enabled, setEnabled] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  // A failed read is not drawn: the last schedules stay and the next heartbeat push reads again. Each new cause is logged once.
  useEffect(() => { if (readError) reportActiveUIEvent({ level: 'warn', event: 'heartbeat.read.failed', surface: 'admin', cause: readError }); }, [readError]);
  const [status, setStatus] = useState<string | null>(null);
  const [editing, setEditing] = useState<HeartbeatSchedule | null>(null);
  const [pendingRelease, setPendingRelease] = useState<{ readonly client: HostClient; readonly agentID: string; readonly attempt: Extract<Pending, { action: 'release' }> } | null>(null);
  const live = useRef(true);
  const readGeneration = useRef(0);
  const mutationEpoch = useRef(0);
  const mutationInFlight = useRef(false);
  const mutationView = useRef<{ readonly client: HostClient; readonly agentID: string } | null>(null);
  const unansweredCreate = useRef<{ readonly client: HostClient; readonly agentID: string; readonly intentKey: string; readonly command: HeartbeatScheduleCreate } | null>(null);
  const observationInFlight = useRef(false);
  const queuedHistory = useRef<string | null>(null);
  const historyRef = useRef(history);
  const clientRef = useRef(client);
  const agentRef = useRef(agentID);
  clientRef.current = client;
  agentRef.current = agentID;
  historyRef.current = history;
  useEffect(() => { live.current = true; return () => { live.current = false; }; }, []);
  const viewMatches = (ownerClient: HostClient, ownerAgent: string) => live.current && clientRef.current === ownerClient && agentRef.current === ownerAgent;
  const mutationBlocksView = () => mutationInFlight.current && mutationView.current?.client === clientRef.current && mutationView.current.agentID === agentRef.current;
  const observe = useCallback(async () => {
    if (!live.current || observationInFlight.current || mutationBlocksView()) return;
    observationInFlight.current = true;
    const generation = ++readGeneration.current;
    const epoch = mutationEpoch.current;
    const ownerClient = client;
    const ownerAgent = agentID;
    const current = () => live.current && generation === readGeneration.current && epoch === mutationEpoch.current
      && viewMatches(ownerClient, ownerAgent) && !mutationBlocksView();
    try {
      const next = (await client.heartbeatList()).filter((s) => s.standing_agent_id === agentID);
      if (!current()) return;
      setSchedules(next);
      const historyIDs = new Set(Object.keys(historyRef.current));
      if (queuedHistory.current !== null) historyIDs.add(queuedHistory.current);
      for (const scheduleID of historyIDs) {
        const observed = await client.heartbeatOccurrences(scheduleID);
        if (!current()) return;
        setHistory((old) => ({ ...old, [scheduleID]: observed }));
        if (queuedHistory.current === scheduleID) queuedHistory.current = null;
      }
      if (current()) setReadError(null);
    } catch (e) {
      if (current()) setReadError(`Heartbeat observations are temporarily unavailable: ${message(e)}`);
    } finally {
      observationInFlight.current = false;
    }
  }, [client, agentID]);
  useEffect(() => {
    let disposed = false;
    readGeneration.current += 1;
    historyRef.current = {};
    queuedHistory.current = null;
    setBusy(false);
    setSchedules(null); setHistory({});
    // Schedules are saved settings and each occurrence is work the host drives: read when either moves. A trigger
    // schedule's Listening is the MCP client's account of its subscription, which moves on mcp.status.
    const stop = subscribePushedRead(client, ['heartbeat', 'global_work', 'mcp.status'], async () => { if (!disposed) await observe(); }, { minGapMs: 500 });
    return () => { disposed = true; readGeneration.current += 1; stop(); };
  }, [client, observe]);
  const submit = async (attempt: Pending, intentKey?: string) => {
    const ownerClient = client;
    const ownerAgent = agentID;
    if (mutationInFlight.current) return;
    const current = () => viewMatches(ownerClient, ownerAgent);
    readGeneration.current += 1;
    mutationEpoch.current += 1;
    mutationInFlight.current = true;
    mutationView.current = { client: ownerClient, agentID: ownerAgent };
    setBusy(true); setError(null);
    const startedAt = performance.now();
    const item = attempt.action === 'release' ? null : { kind: 'schedule', op: attempt.action === 'create' ? 'add' : 'edit', commandId: attempt.command.command_id,
      itemId: attempt.action === 'update' ? attempt.command.schedule_id : 'new' } as const;
    try {
      if (attempt.action === 'release') {
        const o = await once(() => ownerClient.heartbeatRelease(attempt.command, attempt.scheduleID), () => {
          if (live.current) setPendingRelease({ client: ownerClient, agentID: ownerAgent, attempt });
        });
        if (live.current) setPendingRelease((old) => old?.attempt.command.command_id === attempt.command.command_id ? null : old);
        if (!current()) return;
        setHistory((old) => ({ ...old, [attempt.scheduleID]: { occurrences: (old[attempt.scheduleID]?.occurrences ?? []).map((item) => item.occurrence_id === o.occurrence_id ? o : item), hasMore: old[attempt.scheduleID]?.hasMore ?? false } }));
        setStatus(`Occurrence ${o.due_sequence}: ${o.resolution}.`);
        mutationInFlight.current = false;
        await observe(); return;
      }
      const saved = attempt.action === 'create'
        ? await once(() => ownerClient.heartbeatCreate(attempt.command), () => {
            if (intentKey) unansweredCreate.current = { client: ownerClient, agentID: ownerAgent, intentKey, command: attempt.command };
          })
        : await once(() => ownerClient.heartbeatUpdate(attempt.command));
      if (item) reportConfigItemSave(ownerClient, { ...item, itemId: saved.schedule_id, outcome: 'applied', startedAt });
      if (!current()) return;
      if (attempt.action === 'create' && unansweredCreate.current?.command.command_id === attempt.command.command_id) unansweredCreate.current = null;
      mutationInFlight.current = false;
      setReadError(null);
      setSchedules((old) => [...(old ?? []).filter((s) => s.schedule_id !== saved.schedule_id), saved]);
      setStatus(`${saved.enabled ? 'Enabled' : 'Paused'} heartbeat saved.${!saved.enabled ? ' Work already started is unchanged.' : ''}`);
      if (attempt.action === 'create') { setPrompt(''); setEnabled(false); }
      setEditing(null);
    } catch (e) {
      if (item) reportConfigItemSave(ownerClient, { ...item, outcome: definitiveRejection(e) ? 'rejected' : 'failed', startedAt, errorCode: errorCodeOf(e), cause: message(e) });
      if (live.current) {
        if (current()) {
          if (!item) void client.uiEvent({ level: 'warn', event: `heartbeat.${attempt.action}_failed`, surface: 'admin', cause: message(e).slice(0, 200) }).catch(() => undefined);
          if (attempt.action === 'create' && unansweredCreate.current?.command.command_id === attempt.command.command_id)
            setError(`${message(e)} The host did not answer, so this heartbeat may already be saved. Save again with the same draft cannot create a second one. If you change the draft first, check the list above, because the earlier one may exist.`);
          else if (attempt.action === 'release' && !definitiveRejection(e)) setError(`${message(e)} The host did not answer, so the release may not have happened. Retry it below.`);
          else if (definitiveRejection(e)) {
            if (attempt.action === 'release') setPendingRelease((old) => old?.attempt.command.command_id === attempt.command.command_id ? null : old);
            setError(message(e));
          }
          else setError(`${message(e)} The host did not answer. The heartbeat list is refreshing; check it, then try again.`);
        }
      }
    } finally { if (current()) { mutationInFlight.current = false; if (live.current) { setBusy(false); void observe(); } } }
  };
  const create = async () => {
    const ownerClient = client;
    const ownerAgent = agentID;
    const current = () => viewMatches(ownerClient, ownerAgent);
    const timing = editing && draftKey(draftOf(editing)) === draftKey({ kind: timingKind, interval, cron: cronExpr, trigger }) ? savedTiming(editing) : timingFromForm(timingKind, interval, cronExpr, trigger);
    if (typeof timing === 'string') { setError(timing); return; }
    if (!prompt.trim()) { setError('Enter instructions for this heartbeat.'); return; }
    if (editing) {
      const update = changedScheduleFields(editing, timing, prompt, enabled); const fields = updateFields(update);
      if (!fields) { setError(null); setStatus('No changes to save.'); return; }
      void client.uiEvent({ level: 'info', event: 'heartbeat.update.fields', surface: 'admin', cause: fields }).catch(() => undefined);
      await submit({ action: 'update', command: update });
      return;
    }
    const unresolved = unansweredCreate.current;
    const intentKey = createIntentKey(ownerAgent, timing, prompt, enabled);
    if (unresolved && unresolved.client === ownerClient && unresolved.agentID === ownerAgent) {
      if (unresolved.intentKey === intentKey) {
        // The same draft again: resend the same request, so it cannot create a second heartbeat.
        await submit({ action: 'create', command: unresolved.command }, intentKey);
        return;
      }
      // A different draft is its own save. The earlier one got no answer and may or may not exist; the list shows which.
      unansweredCreate.current = null;
      void ownerClient.uiEvent({ level: 'info', event: 'heartbeat.create_superseded', surface: 'admin', cause: 'edited_draft_after_unanswered_save' }).catch(() => undefined);
    }
    setBusy(true); setError(null);
    try {
      const prepared = await ownerClient.heartbeatPrepare(ownerAgent);
      if (!current()) return;
      const command: HeartbeatScheduleCreate = { command_id: crypto.randomUUID(), standing_agent_id: ownerAgent,
        destination: prepared.destination,
        ...timing, prompt: { blocks: [{ type: 'text', text: prompt }] }, enabled,
        first_due_at: new Date(Date.now() + ('interval_seconds' in timing ? timing.interval_seconds * 1000 : 0)).toISOString() };
      await submit({ action: 'create', command }, intentKey);
    } catch (e) { if (current()) setError(message(e)); }
    finally { if (current()) setBusy(false); }
  };
  // Pause names the schedule and turns it off; no other saved setting is sent back over it.
  const pause = (s: HeartbeatSchedule) => {
    void submit({ action: 'update', command: { command_id: crypto.randomUUID(), schedule_id: s.schedule_id, enabled: false } });
  };
  const edit = (s: HeartbeatSchedule) => { readGeneration.current += 1; const draft = draftOf(s); setEditing(s); setPrompt(promptText(s)); setTimingKind(draft.kind); setCronExpr(draft.cron); setTrigger(draft.trigger); setIntervalMinutes(draft.interval); setEnabled(s.enabled); setStatus('Editing this heartbeat.'); };
  const release = (s: HeartbeatSchedule, o: HeartbeatOccurrence) => {
    if (pendingRelease) {
      // The same occurrence again resends the same request. Any other release is its own request; the unanswered one is dropped.
      if (pendingRelease.client === client && pendingRelease.agentID === agentID && pendingRelease.attempt.command.occurrence_id === o.occurrence_id) { void submit(pendingRelease.attempt); return; }
      void client.uiEvent({ level: 'info', event: 'heartbeat.release_superseded', surface: 'admin', cause: 'another_occurrence_after_unanswered_release' }).catch(() => undefined);
      setPendingRelease(null);
    }
    void submit({ action: 'release', scheduleID: s.schedule_id,
      command: { command_id: crypto.randomUUID(), occurrence_id: o.occurrence_id } });
  };
  const readHistory = async (s: HeartbeatSchedule) => {
    if (observationInFlight.current || mutationInFlight.current) {
      queuedHistory.current = s.schedule_id;
      if (live.current) setStatus('Heartbeat history will refresh after the current observation.');
      return;
    }
    const ownerClient = client;
    const ownerAgent = agentID;
    const current = () => viewMatches(ownerClient, ownerAgent);
    const generation = readGeneration.current;
    const epoch = mutationEpoch.current;
    queuedHistory.current = s.schedule_id;
    observationInFlight.current = true;
    setBusy(true); setError(null);
    try {
      const next = await ownerClient.heartbeatOccurrences(s.schedule_id);
      if (current() && generation === readGeneration.current && epoch === mutationEpoch.current && !mutationBlocksView()) {
        setHistory((old) => ({ ...old, [s.schedule_id]: next }));
        if (queuedHistory.current === s.schedule_id) queuedHistory.current = null;
      }
    } catch (e) { if (current() && generation === readGeneration.current && epoch === mutationEpoch.current) setReadError(`Heartbeat history is temporarily unavailable: ${message(e)}`); }
    finally { observationInFlight.current = false; if (current() && live.current) setBusy(false); }
  };
  return <section className="heartbeat" id="agent-heartbeats" tabIndex={-1} aria-label="Agent heartbeats">
    <HeartbeatScheduleHeader />
    <HeartbeatPauseAll client={client} version={schedules} onChanged={() => void observe()} />
    {error && <p role="alert" className="heartbeat__error"><CodedMessage text={error} /></p>}
    {pendingRelease?.client === client && pendingRelease.agentID === agentID && <p role="status">The last release got no answer from the host. <button type="button" disabled={busy} onClick={() => void submit(pendingRelease.attempt)}>Retry the same release</button></p>}
    {status && <p role="status">{status}</p>}
    <div className="heartbeat__actions"><button type="button" disabled={busy} onClick={() => { setError(null); void observe(); }}>Refresh heartbeats</button></div>
    {schedules === null ? null : schedules.length === 0 ? <p>No heartbeats configured for this agent.</p> : schedules.map((s) => { const badRun = badRunText(s); return <article key={s.schedule_id} className="heartbeat__schedule">
      <div className="heartbeat__heading"><StatusIndicator state={badRun ? stateFor('failed') : s.enabled ? stateFor('healthy') : stateFor('unavailable')} showWord={false} /><strong>{!s.enabled ? (s.paused_by === 'pause_all' ? 'Paused by Pause all' : 'Paused') : 'Enabled'}</strong><span title={s.trigger ? triggerRules(s.trigger) : undefined}>{timingLabel(s)}</span></div>
      <HeartbeatScheduleTiming schedule={s} />
      <p className="heartbeat__prompt">{s.prompt.blocks.map((b) => b.text ?? '').join('\n')}</p>
      {badRun && <p className="heartbeat__error">{badRun}</p>}
      <div className="heartbeat__actions">{s.enabled && <button type="button" disabled={busy} onClick={() => pause(s)}>Pause new occurrences</button>}<button type="button" disabled={busy} onClick={() => edit(s)}>Edit heartbeat</button><button type="button" disabled={busy} onClick={() => void readHistory(s)}>Read occurrence history</button><HeartbeatDelete client={client} schedule={s} disabled={busy} onDeleted={() => { setStatus('Heartbeat deleted. Work already queued or accepted for it is unchanged.'); void observe(); }} /></div>
      {history[s.schedule_id] && <div aria-label="Heartbeat occurrences">
        {history[s.schedule_id].occurrences.length === 0 ? <p>No occurrences recorded.</p> : history[s.schedule_id].occurrences.map((o) => <div key={o.occurrence_id}><p>#{o.due_sequence} · {when(o.due_at)} · {occurrenceLabel(o)}</p>{canReleaseOccurrence(o) && <><button type="button" disabled={busy} onClick={() => release(s, o)}>Release occurrence {o.due_sequence}</button><small className="heartbeat__help" title="Nothing is run again, and other runs of this heartbeat are unchanged.">Takes this run back if it is still queued, or clears its reason and alert if it is over.</small></>}</div>)}
        {history[s.schedule_id].hasMore && <p>Showing the 20 most recent occurrences; older ones are retained by the host.</p>}
      </div>}
    </article>; })}
    <form onSubmit={(e) => { e.preventDefault(); void create(); }}>
      <h4>{editing ? 'Edit heartbeat' : 'New heartbeat'}</h4>
      {editing && <button type="button" disabled={busy} onClick={() => { setEditing(null); setPrompt(''); setEnabled(false); }}>Cancel edit</button>}
      <p className="heartbeat__help" title="The scheduled prompt is queued into this agent’s fixed conversation. The next shared inbox turn uses that conversation’s current selection.">Each run is queued into this agent’s own conversation.</p>
      <HeartbeatTimingFields kind={timingKind} interval={interval} cron={cronExpr} trigger={trigger} disabled={busy} client={client} onKind={setTimingKind} onInterval={setIntervalMinutes} onCron={setCronExpr} onTrigger={setTrigger} />
      <label>Instructions<textarea rows={3} maxLength={60000} value={prompt} disabled={busy} onChange={(e) => setPrompt(e.target.value)} placeholder="What should this agent check or work on?" /></label>
      <label className="heartbeat__check"><input type="checkbox" checked={enabled} disabled={busy} onChange={(e) => setEnabled(e.target.checked)} />Enable recurring work when saved</label>
      <button type="submit" disabled={busy || !prompt.trim()}>{editing ? 'Save heartbeat changes' : 'Save heartbeat'}</button>
    </form>
  </section>;
}
