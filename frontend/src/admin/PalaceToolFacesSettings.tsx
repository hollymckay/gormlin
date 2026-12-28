import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { createPushedReadController, ReadInvalidated, throwReadFailures, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import { acrossDrops } from '../bridge/acrossDrops';
import type { HostClient, HostReady } from '../bridge/client';
import type { PalaceAccessLevel, PalaceFaceState, PalaceToolFaceConfig } from '../bridge/configClient';
import { adminErrorText } from './adminErrorText';
import { adminTime } from './adminTime';
import './PalaceToolFacesSettings.css';

const levels: readonly PalaceAccessLevel[] = ['none', 'read', 'write'];
interface AccessRow { readonly key: string; readonly name: string; readonly level: PalaceAccessLevel }
interface FaceDraft extends Omit<PalaceToolFaceConfig, 'families' | 'access'> {
  readonly draftKey: string; readonly familiesText: string; readonly accessDefault: PalaceAccessLevel; readonly accessRows: readonly AccessRow[];
}
const faceToDraft = (faces: readonly PalaceToolFaceConfig[]): FaceDraft[] => faces.map((face) => ({
  id: face.id, enabled: face.enabled, label: face.label, listen: face.listen, hook_enabled: face.hook_enabled,
  role: face.role ?? '', allow_remote: face.allow_remote === true,
  draftKey: crypto.randomUUID(), familiesText: face.families.join('\n'), accessDefault: face.access.default ?? 'read',
  accessRows: Object.entries(face.access.databases ?? {}).map(([name, level]) => ({ key: crypto.randomUUID(), name, level })),
}));
const blankFace = (): FaceDraft => ({ id: '', label: '', enabled: false, listen: '127.0.0.1:0', hook_enabled: false, role: '', allow_remote: false,
  draftKey: crypto.randomUUID(), familiesText: '', accessDefault: 'read', accessRows: [] });
const cloneDrafts = (faces: readonly FaceDraft[]): FaceDraft[] => faces.map((face) => ({ ...face, accessRows: face.accessRows.map((row) => ({ ...row })) }));
function facesForSave(drafts: readonly FaceDraft[]): PalaceToolFaceConfig[] {
  return drafts.map((face, index) => {
    const names = new Set<string>();
    for (const row of face.accessRows) {
      if (row.name.trim() === '') throw new Error(`Face ${face.id || index + 1}: database override name cannot be blank.`);
      if (row.name.trim() !== row.name) throw new Error(`Face ${face.id || index + 1}: database name ${JSON.stringify(row.name)} has leading or trailing spaces.`);
      if (names.has(row.name)) throw new Error(`Face ${face.id || index + 1}: database override ${JSON.stringify(row.name)} is listed more than once.`);
      names.add(row.name);
    }
    const families = face.familiesText === '' ? [] : face.familiesText.split(/\r?\n/);
    if (families[families.length - 1] === '' && /\r?\n$/.test(face.familiesText)) families.pop();
    return { id: face.id, enabled: face.enabled, label: face.label, listen: face.listen, hook_enabled: face.hook_enabled,
      ...(face.role ? { role: face.role } : {}), ...(face.allow_remote ? { allow_remote: true } : {}),
      families, access: { default: face.accessDefault, databases: Object.fromEntries(face.accessRows.map((row) => [row.name, row.level])) } };
  });
}

function accessText(access?: { readonly default?: PalaceAccessLevel; readonly databases?: Readonly<Record<string, PalaceAccessLevel>> }): string {
  const entries = Object.entries(access?.databases ?? {}).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0).map(([name, level]) => `${name}=${level}`).join(', ');
  return `default ${access?.default || 'read'}${entries ? ` · ${entries}` : ''}`;
}
function RuntimeObservation({ face, savedFace, live }: { readonly face: PalaceFaceState | undefined; readonly savedFace?: FaceDraft; readonly live: boolean }) {
  if (!face) return null;
  const savedFamilies = savedFace?.familiesText === '' ? [] : savedFace?.familiesText.split(/\r?\n/);
  if (savedFamilies?.[savedFamilies.length - 1] === '' && savedFace?.familiesText.endsWith('\n')) savedFamilies.pop();
  const savedAccess = savedFace ? { default: savedFace.accessDefault, databases: Object.fromEntries(savedFace.accessRows.map((row) => [row.name, row.level])) } : undefined;
  const matched = savedFace !== undefined && face.id === savedFace.id && face.label === savedFace.label && face.listen === savedFace.listen
    && JSON.stringify(face.families) === JSON.stringify(savedFamilies ?? []) && face.hook_enabled === savedFace.hook_enabled && (face.role ?? '') === (savedFace.role ?? '') && accessText(face.access) === accessText(savedAccess);
  const state = !face.configured ? 'not configured' : face.serving ? 'serving' : face.cause ? 'failed' : 'stopped';
  return <div className="palaceFaces__runtime" aria-label="Runtime observation">
    <strong>{state}</strong>
    {face.address && <span>Address: <code>{face.address}</code></span>}
    {savedFace && !matched && <span>Running with settings different from the saved ones.</span>}
    <details><summary>Observed active face settings</summary><span>Role: {face.role || 'none'}{face.allow_remote ? ' · non-loopback allowed' : ''} · Families: {face.families.join(', ') || 'none'} · hook {face.hook_enabled ? 'enabled' : 'disabled'}</span><span>Database access: {accessText(face.access)}</span></details>
    {face.cause && <span className="palaceFaces__error">{face.cause}</span>}
    {face.unavailable?.length ? <span>Unavailable families: {face.unavailable.join(', ')}</span> : null}
  </div>;
}

function AccessTable({ face, disabled, onChange }: { readonly face: FaceDraft; readonly disabled: boolean; readonly onChange: (rows: readonly AccessRow[], defaultLevel?: PalaceAccessLevel) => void }) {
  return <fieldset className="palaceFaces__access"><legend>Database access</legend>
    <label>Default for every other database<select disabled={disabled} value={face.accessDefault} onChange={(event) => onChange(face.accessRows, event.target.value as PalaceAccessLevel)}>{levels.map((level) => <option key={level}>{level}</option>)}</select></label>
    <div className="palaceFaces__overrides">{face.accessRows.map((row) => <div className="palaceFaces__override" key={row.key}>
      <label>Exact database name<input disabled={disabled} value={row.name} onChange={(event) => onChange(face.accessRows.map((item) => item.key === row.key ? { ...item, name: event.target.value } : item))} /></label>
      <label>Access<select disabled={disabled} value={row.level} onChange={(event) => onChange(face.accessRows.map((item) => item.key === row.key ? { ...item, level: event.target.value as PalaceAccessLevel } : item))}>{levels.map((item) => <option key={item}>{item}</option>)}</select></label>
      <button type="button" disabled={disabled} onClick={() => onChange(face.accessRows.filter((item) => item.key !== row.key))}>Remove override</button>
    </div>)}</div>
    <button type="button" disabled={disabled} onClick={() => onChange([...face.accessRows, { key: crypto.randomUUID(), name: '', level: 'read' }])}>Add database override</button>
  </fieldset>;
}

// disabled holds every control while a save runs: its readback replaces the draft.
function FaceEditor({ face, index, runtime, savedFace, live, disabled, onChange, onRemove }: {
  readonly face: FaceDraft; readonly index: number; readonly runtime?: PalaceFaceState; readonly savedFace?: FaceDraft; readonly live: boolean;
  readonly disabled: boolean; readonly onChange: (face: FaceDraft) => void; readonly onRemove: () => void;
}) {
  const set = (patch: Partial<FaceDraft>) => onChange({ ...face, ...patch });
  return <article className="palaceFaces__face" aria-labelledby={`palace-face-title-${index}`}>
    <header><h3 id={`palace-face-title-${index}`}>{face.id || `New face ${index + 1}`}</h3><button type="button" disabled={disabled} onClick={onRemove}>Remove face</button></header>
    <div className="palaceFaces__fields">
      <label>Stable face ID<input disabled={disabled} value={face.id} onChange={(event) => set({ id: event.target.value })} autoComplete="off" /></label>
      <label>Display label<input disabled={disabled} value={face.label} onChange={(event) => set({ label: event.target.value })} /></label>
      <label>Listen address (host:port)<input disabled={disabled} value={face.listen} onChange={(event) => set({ listen: event.target.value })} spellCheck={false} /></label>
      <label>Role (standing agent whose tools this face serves)<input disabled={disabled} value={face.role ?? '' } onChange={(event) => set({ role: event.target.value })} placeholder="agent:prime:main" autoComplete="off" spellCheck={false} /></label>
      <label className="palaceFaces__check"><input disabled={disabled} type="checkbox" checked={face.allow_remote === true} onChange={(event) => set({ allow_remote: event.target.checked })} />Allow non-loopback listen address</label>
      <label className="palaceFaces__check"><input disabled={disabled} type="checkbox" checked={face.enabled} onChange={(event) => set({ enabled: event.target.checked })} />Enabled</label>
      <label className="palaceFaces__check"><input disabled={disabled} type="checkbox" checked={face.hook_enabled} onChange={(event) => set({ hook_enabled: event.target.checked })} />Hook enabled</label>
      <label className="palaceFaces__wide">Exposed tool families, one exact family name per line<textarea disabled={disabled} rows={3} value={face.familiesText} onChange={(event) => set({ familiesText: event.target.value })} spellCheck={false} /></label>
    </div>
    <AccessTable face={face} disabled={disabled} onChange={(rows, defaultLevel) => set(defaultLevel === undefined ? { accessRows: rows } : { accessRows: rows, accessDefault: defaultLevel })} />
    <RuntimeObservation face={runtime} savedFace={savedFace} live={live} />
  </article>;
}

export function PalaceToolFacesSettings({ client, ready, visible = true }: {
  readonly client: HostClient; readonly ready?: HostReady | null; readonly visible?: boolean;
}) {
  const [saved, setSaved] = useState<FaceDraft[]>([]);
  const [draft, setDraft] = useState<FaceDraft[]>([]); const [error, setError] = useState<string | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null); const [busy, setBusy] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [runtime, setRuntime] = useState<{ capturedAt: string; composed: boolean; faces: readonly PalaceFaceState[] } | null>(null);
  const [runtimeError, setRuntimeError] = useState<string | null>(null);
  const owner = useRef<PushedReadController | null>(null);
  // Command admission outlives presentation invalidation and hidden retained panes.
  const pendingSave = useRef<symbol | null>(null);
  const shown = useRef(visible); shown.current = visible;
  const version = useRef(0);
  const generation = useRef(0);
  const reset = useRef<number | null>(null);
  const dirty = JSON.stringify(draft) !== JSON.stringify(saved);
  const hasDraft = useRef(dirty); hasDraft.current = dirty;
  const changeDraft: typeof setDraft = (next) => { version.current++; hasDraft.current = true; setDraft(next); };
  useLayoutEffect(() => {
    const controller = createPushedReadController(client, 'config', async guard => {
      const requestedReset = reset.current;
      const editVersion = version.current;
      setRefreshing(previous => guard.isCurrent() ? true : previous);
      // Both authorities are awaited, even when either one refuses.
      const results = await Promise.allSettled([
        client.readConfig(),
        acrossDrops(() => client.hostDiagnostics({ sections: ['tool_faces'], limit: 0 })).then(reply => {
          const failure = reply.section_errors?.tool_faces;
          if (failure) throw failure;
          if (!reply.tool_faces) throw new Error('Host diagnostics omitted the tool_faces section.');
          return { capturedAt: reply.captured_at, composed: reply.tool_faces.composed, faces: reply.tool_faces.faces };
        }),
      ]);
      try {
        guard.check();
        const [config, diagnostics] = results;
        if (config.status === 'fulfilled') {
          const mayReset = !hasDraft.current || requestedReset === version.current;
          if (mayReset && editVersion === version.current) {
            const rows = faceToDraft(config.value.palace_tool_faces);
            const current = () => guard.isCurrent() && editVersion === version.current;
            setSaved(previous => current() ? rows : previous);
            setDraft(previous => current() ? cloneDrafts(rows) : previous);
          }
          setReadError(previous => guard.isCurrent() ? null : previous);
        } else setReadError(previous => guard.isCurrent() ? adminErrorText(config.reason, 'Palace face configuration could not be read.') : previous);
        if (diagnostics.status === 'fulfilled') {
          setRuntime(previous => guard.isCurrent() ? diagnostics.value : previous);
          setRuntimeError(previous => guard.isCurrent() ? null : previous);
        } else {
          setRuntime(previous => guard.isCurrent() ? null : previous);
          setRuntimeError(previous => guard.isCurrent() ? adminErrorText(diagnostics.reason, 'Live face status could not be read.') : previous);
        }
        const failures = results.flatMap(result => result.status === 'rejected' ? [result.reason] : []);
        console[failures.length ? 'warn' : 'info']('host.pane.reader_completed', {
          pane: 'admin', reader: 'admin.palace-tool-faces', epoch: guard.epoch,
          cause: failures.length ? 'required-read-refused' : 'read-complete',
          config: config.status, diagnostics: diagnostics.status,
        });
        throwReadFailures(failures);
      } catch (cause) {
        if (!guard.isCurrent()) console.info('host.pane.reader_invalidated', {
          pane: 'admin', reader: 'admin.palace-tool-faces', epoch: guard.epoch, cause: 'superseded',
        });
        throw cause;
      } finally {
        if (guard.isCurrent() && reset.current === requestedReset) reset.current = null; // a read that was superseded leaves it to the next one
        setRefreshing(previous => guard.isCurrent() ? false : previous);
      }
    }, { isCurrent: () => shown.current, initialRead: false });
    owner.current = controller;
    return () => { generation.current++; controller.dispose(); if (owner.current === controller) owner.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    if (!visible) { generation.current++; reset.current = null; owner.current?.invalidate(); }
    else void owner.current?.refresh().catch(() => undefined);
  }, [client, visible]);
  const refresh = useCallback(async (_epoch: number, context: RecoveryContext) => {
    if (!owner.current) throw new ReadInvalidated();
    await owner.current.refresh(context);
  }, []);
  const invalidate = useCallback(() => { generation.current++; reset.current = null; owner.current?.invalidate(); }, []);
  usePaneRecoveryReader({ id: 'admin.palace-tool-faces', refresh, invalidate, visible });
  const refreshRuntime = () => owner.current?.refresh().catch(() => undefined);
  const save = async () => {
    const controller = owner.current;
    if (!controller || pendingSave.current !== null) return;
    const command = Symbol('palace-face-save');
    pendingSave.current = command;
    let applied = false;
    const editVersion = version.current;
    const admitted = generation.current;
    const current = () => owner.current === controller && shown.current && admitted === generation.current;
    setBusy(true); setError(null); setStatus(null);
    try {
      const serializedFaces = facesForSave(draft);
      const receipt = await client.applyConfig({ patch: { palace_tool_faces: serializedFaces } });
      if (!current()) return;
      if (receipt.outcome !== 'applied' || receipt.resulting_revision === null) {
        setError(previous => current() ? (receipt.message || receipt.outcome) : previous); return;
      }
      applied = true;
      setStatus(previous => current() ? (receipt.consumer_errors.length
        ? `Saved. Consumer reported: ${receipt.consumer_errors.join(' · ')}` : 'Face configuration saved.') : previous);
      reset.current = editVersion;
      await controller.refresh();
    } catch (cause) {
      if (applied && cause instanceof ReadInvalidated) return; // a cut read: the next connection reads again
      const detail = adminErrorText(cause, 'Palace face configuration save or readback failed.');
      setError(previous => current() ? (applied ? `Saved, but readback failed: ${detail}` : detail) : previous);
    } finally {
      // Settle accepted work even when its observations are no longer current.
      if (pendingSave.current === command) pendingSave.current = null;
      setBusy(previous => pendingSave.current === null ? false : previous);
    }
  };
  const liveRuntime = runtime !== null;
  const runtimeFaces = runtime?.faces ?? ready?.tool_faces ?? (ready?.tool_face ? [ready.tool_face] : []);
  const removedRuntime = runtimeFaces.filter((item) => item.id && !draft.some((face) => face.id === item.id || saved.some((previous) => previous.draftKey === face.draftKey && previous.id === item.id)));
  const duplicateID = draft.some((face, index) => face.id !== '' && draft.findIndex((item) => item.id === face.id) !== index);
  return <section className="palaceFaces" aria-labelledby="palace-faces-heading">
    <header><h2 id="palace-faces-heading">Memory tool servers</h2><p title="Each server has its own address and database access. An omitted access default means read.">Each server has its own address and database access.</p></header>
    {duplicateID && <p className="palaceFaces__error" role="alert">Server IDs must be unique.</p>}
    <p className="palaceFaces__notice" title="A server with any database set to none cannot enable the hook or palace_backup. Exact database names are preserved.">Listen addresses must be host:port and cannot collide.</p>
    <div className="palaceFaces__runtimeHeader"><span>{runtime ? (runtime.composed ? `Captured ${adminTime(runtime.capturedAt)}. ` : `No servers started when Gormlin launched. Captured ${adminTime(runtime.capturedAt)}. `) : 'Running servers unknown. '}{dirty ? 'Unsaved edits are not running yet.' : 'No unsaved edits.'}</span><button type="button" onClick={() => void refreshRuntime()} disabled={refreshing || busy}>{refreshing ? 'Refreshing…' : 'Refresh saved and runtime state'}</button></div>
    {runtimeError && <p className="palaceFaces__error" role="alert"><CodedMessage text={runtimeError} /> {ready?.tool_faces || ready?.tool_face ? 'Showing startup host-ready data as a labeled fallback.' : 'No startup runtime observation is available.'}</p>}
    <div className="palaceFaces__list">{draft.map((face, index) => {
      const savedFace = saved.find((item) => item.draftKey === face.draftKey);
      const runtimeID = savedFace?.id || face.id;
      return <FaceEditor key={face.draftKey} face={face} index={index} live={liveRuntime} disabled={busy} savedFace={savedFace} runtime={runtimeFaces.find((item) => item.id === runtimeID)} onChange={(next) => changeDraft((items) => items.map((item) => item.draftKey === face.draftKey ? next : item))} onRemove={() => changeDraft((items) => items.filter((item) => item.draftKey !== face.draftKey))} />;
    })}</div>
    {removedRuntime.length > 0 && <div className="palaceFaces__list" aria-label="Runtime observations without a draft face"><h3>Runtime observations without a draft face</h3>{removedRuntime.map((face) => <div className="palaceFaces__runtime" key={face.id}><strong>{face.id} · {liveRuntime ? 'live observation' : 'startup host-ready snapshot'} · revision {face.config_revision}</strong><span>{face.serving ? 'Serving' : face.cause ? 'Failed' : 'Not serving'} · bound address: <code>{face.address || 'none reported'}</code></span>{saved.some((item) => item.id === face.id) ? <span>This face remains in saved configuration but is removed from the current draft.</span> : <span>No matching saved face.</span>}{face.cause && <span className="palaceFaces__error">{face.cause}</span>}</div>)}</div>}
    <div className="palaceFaces__actions"><span>{dirty ? 'Unsaved changes' : 'All changes saved'}</span><button type="button" disabled={busy} onClick={() => changeDraft((items) => [...items, blankFace()])}>Add face</button><button type="button" disabled={busy || !dirty} onClick={() => { changeDraft(cloneDrafts(saved)); setError(null); setStatus(null); reset.current = version.current; void refreshRuntime(); }}>Discard</button><button className="palaceFaces__primary" type="button" disabled={busy || !dirty} onClick={() => void save()}>{busy ? 'Saving…' : 'Save faces'}</button></div>
    {(error ?? readError) && <p className="palaceFaces__error" role="alert"><CodedMessage text={error ?? readError ?? ''} /></p>}{status && <p role="status">{status}</p>}
  </section>;
}
