import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';
import type { HostClient } from '../bridge/client';
import type { StorageReply, StorageSettings } from '../bridge/storageClient';
import { CodedMessage } from '../shell/CodedMessage';
import { adminErrorText } from './adminErrorText';
import { STORAGE_FIELDS, formatBytes, kindWord, parseWhole, skipWord, unitWord, type StorageFieldSpec, type StorageKey } from './storageWords';
import './storage.css';

type Drafts = Readonly<Record<StorageKey, string>>;
type Problems = Readonly<Partial<Record<StorageKey, string>>>;

const draftsOf = (settings: StorageSettings): Drafts =>
  Object.fromEntries(STORAGE_FIELDS.map((field) => [field.key, String(settings[field.key])])) as Drafts;

const AREAS = [['job_envelopes', 'Job records'], ['job_logs', 'Command output logs'], ['transcripts', 'Conversations'], ['archive', 'Archived (jobs moved as they are, conversations compressed)']] as const;

function Field({ spec, value, problem, saved, defaultValue, disabled, onChange }: {
  readonly spec: StorageFieldSpec; readonly value: string; readonly problem?: string; readonly saved: number; readonly defaultValue: number;
  readonly disabled: boolean; readonly onChange: (value: string) => void;
}) {
  const id = `storage-${spec.key}`;
  const now = parseWhole(value);
  const meaning = now === undefined ? '' : now === 0 ? 'Never.' : `After ${now} ${unitWord(spec.unit, now)}.`;
  return <div className="storage__field">
    <label htmlFor={id}>{spec.label}</label>
    <div className="storage__input"><input id={id} inputMode="numeric" autoComplete="off" spellCheck={false} value={value} disabled={disabled}
      aria-invalid={problem ? true : undefined} aria-describedby={`${id}-help`} onChange={(event) => onChange(event.target.value)} /><span>{spec.unit} (0 = never)</span></div>
    <p id={`${id}-help`} className="storage__help">{spec.help} {meaning} Default: {defaultValue === 0 ? 'never' : `${defaultValue} ${unitWord(spec.unit, defaultValue)}`}.{saved !== now && now !== undefined ? ' Not saved yet.' : ''}</p>
    {problem && <p role="alert" className="storage__error">{problem}</p>}
  </div>;
}

function SweepResult({ reply }: { readonly reply: StorageReply }) {
  const sweep = reply.sweep;
  if (!sweep) return reply.message ? <p role="status" className="storage__result">{reply.message}</p> : null;
  // Sizes of the files a pass changed; items that failed are not in these totals.
  const saved = sweep.bytes_before - sweep.bytes_after;
  return <div role="status" className="storage__result">
    <p>{sweep.message || `Archived ${sweep.archived}${sweep.deleted ? `, deleted ${sweep.deleted}` : ''}${sweep.failed ? `, ${sweep.failed} failed (they will be tried again next pass)` : ''}.`}</p>
    <p className="storage__help">Took {(sweep.elapsed_ms / 1000).toFixed(1)} s.{saved > 0 && ` Files now take about ${formatBytes(saved)} less.`}</p>
    {sweep.kinds.length > 0 && <ul>{sweep.kinds.map((kind) => <li key={kind.kind}>
      <strong>{kindWord(kind.kind)}</strong>: {[kind.archived || !kind.deleted ? `archived ${kind.archived}` : '', kind.deleted ? `deleted ${kind.deleted}` : ''].filter(Boolean).join(', ')}{kind.failed ? `, failed ${kind.failed}` : ''}
      {kind.skipped.length > 0 && <> — left alone: {kind.skipped.map((skip) => `${skip.count} ${skipWord(skip.reason)}`).join(', ')}</>}</li>)}</ul>}
  </div>;
}

/** Admin > Storage: when finished commands are deleted, when other old jobs and conversations are archived and when archived ones are deleted, how much room each area takes, and a Run now button. */
export function StoragePanel({ client, archives }: { readonly client: HostClient; readonly archives?: ReactNode }) {
  const [reply, setReply] = useState<StorageReply | null>(null);
  const [drafts, setDrafts] = useState<Drafts | null>(null);
  const [problems, setProblems] = useState<Problems>({});
  // The saved setting is the opposite way round (keep_superseded_run_transcripts, false by default), so cleaning stays on for settings saved before it existed.
  const [prune, setPrune] = useState(true);
  const [sizes, setSizes] = useState<StorageReply | null>(null);
  const [sweep, setSweep] = useState<StorageReply | null>(null);
  const [busy, setBusy] = useState<'save' | 'sweep' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  const readSizes = useCallback(async () => {
    try { const next = await client.storageSizes(); if (mounted.current) setSizes(next); }
    catch (cause) { if (mounted.current) setError(adminErrorText(cause, 'The sizes could not be measured.')); }
  }, [client]);
  useEffect(() => {
    void (async () => {
      try { const next = await client.storageRead(); if (!mounted.current) return; setReply(next); setDrafts(draftsOf(next.settings)); setPrune(!next.settings.keep_superseded_run_transcripts); void readSizes(); }
      catch (cause) { if (mounted.current) setError(adminErrorText(cause, 'Storage settings could not be read.')); }
    })();
  }, [client, readSizes]);
  const save = async () => {
    if (!drafts || !reply) return;
    // The host keeps the saved thresholds this page does not show; they go back unchanged with the one that is shown.
    const local: Partial<Record<StorageKey, string>> = {}; const values: Record<string, number | boolean> = { ...reply.settings, keep_superseded_run_transcripts: !prune };
    for (const field of STORAGE_FIELDS) {
      const whole = parseWhole(drafts[field.key]);
      if (whole === undefined) local[field.key] = `${field.label}: enter a whole number of ${field.unit}, or 0 for never.`; else values[field.key] = whole;
    }
    setProblems(local); setError(null); setStatus(null);
    if (Object.keys(local).length > 0) return;
    setBusy('save');
    try {
      const next = await client.storageSave(values as unknown as StorageSettings);
      if (!mounted.current) return;
      setReply(next); setDrafts(draftsOf(next.settings)); setPrune(!next.settings.keep_superseded_run_transcripts);
      setProblems(Object.fromEntries(next.problems.map((problem) => [problem.field, problem.message])) as Problems);
      setStatus(next.message);
    } catch (cause) { if (mounted.current) setError(adminErrorText(cause, 'The storage settings could not be saved.')); }
    finally { if (mounted.current) setBusy(null); }
  };
  const runNow = async () => {
    setBusy('sweep'); setError(null); setStatus(null); setSweep(null);
    try { const next = await client.storageSweepNow(); if (!mounted.current) return; setSweep(next); if (next.sweeper_running) void readSizes(); }
    catch (cause) { if (mounted.current) setError(adminErrorText(cause, 'The cleanup could not be run.')); }
    finally { if (mounted.current) setBusy(null); }
  };
  const dirty = Boolean(reply && drafts && (prune === reply.settings.keep_superseded_run_transcripts || STORAGE_FIELDS.some((field) => drafts[field.key].trim() !== String(reply.settings[field.key]))));
  const renderFields = (group: StorageFieldSpec['group']) => reply && drafts && STORAGE_FIELDS.filter((field) => field.group === group).map((field) =>
    <Field key={field.key} spec={field} value={drafts[field.key]} problem={problems[field.key]} saved={reply.settings[field.key]} defaultValue={reply.defaults[field.key]}
      disabled={busy !== null} onChange={(value) => setDrafts({ ...drafts, [field.key]: value })} />);
  return <section className="adminView__section storage" aria-labelledby="admin-storage-heading">
    <header className="adminView__pageHeader"><h1 id="admin-storage-heading">Storage</h1>
      <p>Finished commands are deleted once they are old enough: their result is already in the conversation. Old finished child, DAG and goal jobs and idle conversations are archived: moved out of the way, still listed and readable, and you can restore them. Archived ones can then be deleted for good after the time you set. 0 means never. A change here takes effect at the next cleanup pass; no restart needed.</p></header>
    {error && <p role="alert" className="storage__error"><CodedMessage text={error} /></p>}
    {status && !error && <p role="status" className="storage__help">{status}</p>}
    {!reply || !drafts ? <p className="storage__help">Reading storage settings.</p> : <>
      <div className="adminRuntime__card storage__card">
        <h2>Archive</h2>
        {renderFields('archive')}
      </div>
      <div className="adminRuntime__card storage__card storage__delete">
        <h2>Delete</h2>
        <p className="storage__warning">Deleting is permanent. Finished commands are deleted without being archived first. Everything else is deleted only once it is archived, counted from the day it was archived; the default keeps archived conversations and child, DAG and goal jobs forever.</p>
        {renderFields('delete')}
      </div>
      <div className="adminRuntime__card storage__card">
        <h2>Run evidence copies</h2>
        <div className="storage__field">
          <label htmlFor="storage-prune-run-evidence"><input id="storage-prune-run-evidence" type="checkbox" checked={prune} disabled={busy !== null} aria-describedby="storage-prune-run-evidence-help"
            onChange={(event) => setPrune(event.target.checked)} /> Remove older copies of a finished run's transcripts</label>
          <p id="storage-prune-run-evidence-help" className="storage__help">Earlier versions saved a new full copy of each conversation every time a run's evidence refreshed. When a run has finished, the cleanup pass keeps the newest copy of each conversation and deletes the older ones. The conversations themselves are not touched. On by default.{prune === reply.settings.keep_superseded_run_transcripts ? ' Not saved yet.' : ''}</p>
        </div>
      </div>
      <div className="storage__actions">
        <button type="button" className="storage__primary" disabled={busy !== null || !dirty} onClick={() => void save()}>{busy === 'save' ? 'Saving' : 'Save'}</button>
        {dirty && <button type="button" disabled={busy !== null} onClick={() => { setDrafts(draftsOf(reply.settings)); setPrune(!reply.settings.keep_superseded_run_transcripts); setProblems({}); }}>Discard changes</button>}
      </div>
      <div className="adminRuntime__card storage__card">
        <h2>How much room it takes</h2>
        {!sizes ? <p className="storage__help">Measuring.</p> : sizes.sizes
          ? <dl className="storage__sizes">{AREAS.map(([key, label]) => <div key={key}><dt>{label}</dt><dd>{formatBytes(sizes.sizes![key].bytes)} in {sizes.sizes![key].files.toLocaleString()} files</dd></div>)}
            {sizes.sizes.archive_expanded_temp.files > 0 && <div><dt>Temporary readable copies of archived conversations (removed again by themselves)</dt><dd>{formatBytes(sizes.sizes.archive_expanded_temp.bytes)} in {sizes.sizes.archive_expanded_temp.files.toLocaleString()} files</dd></div>}</dl>
          : <p className="storage__help">{sizes.message || 'Sizes are not available.'}</p>}
        <div className="storage__actions">
          <button type="button" disabled={busy !== null} onClick={() => void readSizes()}>Measure again</button>
        </div>
      </div>
      <div className="adminRuntime__card storage__card">
        <h2>Clean up now</h2>
        <p className="storage__help">Runs one pass with the saved settings, the same pass that runs by itself after start-up and every hour. Save any changes first.{dirty ? ' You have unsaved changes; they are not used.' : ''}</p>
        <div className="storage__actions">
          <button type="button" disabled={busy !== null} onClick={() => void runNow()}>{busy === 'sweep' ? 'Cleaning up' : 'Run now'}</button>
        </div>
        {sweep && <SweepResult reply={sweep} />}
      </div>
    </>}
    {archives}
  </section>;
}
