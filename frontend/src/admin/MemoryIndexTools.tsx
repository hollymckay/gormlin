import { CodedMessage } from '../shell/CodedMessage';
import StatusIndicator from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import type { MemoryBankController } from './useMemoryBankController';
import type { MemoryIndexController } from './useMemoryIndexController';
import { isIndexPreparing } from './useMemoryIndexController';
import { amountText, durationText, estimateCostText, estimateTimeText, estimateTokenBasisText, liveRemainingSeconds } from './indexEstimateText';
import type { PalaceIndexEstimate } from '../bridge/generated/palace.gen';
import './memoryBank.css';

const stateKind = (value: string) => value === 'queued' ? 'pending' : value === 'running' ? 'running' : value === 'stopping' ? 'holding' : value === 'stopped' ? 'cancelled' : value === 'interrupted' ? 'stale' : value === 'completed' ? 'completed' : value === 'completed_errors' ? 'failed' : 'no-data';
const stateWord = (value: string): string => value === 'completed_errors' ? 'completed with errors' : value || 'not reported';
const explain = (mode: string): string => mode === 'missing' ? 'Missing indexes only: records without a saved vector.' : mode === 'repair' ? 'Repair: missing or incompatible vectors.' : 'All: explicitly re-embed every eligible saved record.';

function RunIssues({ controller, run }: { readonly controller: MemoryIndexController; readonly run: NonNullable<MemoryIndexController['status']>['run'] }) {
  if (run === null || run.issues.length === 0) return null;
  const issueEnd = Math.min(run.issue_total, run.issue_offset + run.issues.length);
  return <section className="memoryBank__indexIssues" aria-label="Index issues">
    <h3>Issues {run.issue_offset + 1}–{issueEnd} of {run.issue_total}</h3>
    <ul>{run.issues.map((item) => <li key={`${item.memory_id}-${item.code}`}><strong>#{item.memory_id} · {item.state}</strong><span>{item.code}: {item.message || 'No further detail was provided.'}</span></li>)}</ul>
    <div className="memoryBank__pagination">
      <button type="button" onClick={() => controller.loadIssues(Math.max(0, run.issue_offset - 20))} disabled={run.issue_offset === 0 || controller.loading}>Previous issues</button>
      <button type="button" onClick={() => controller.loadIssues(run.issue_offset + 20)} disabled={issueEnd >= run.issue_total || controller.loading}>Next issues</button>
    </div>
  </section>;
}

function confirmLabel(e: PalaceIndexEstimate): string {
  const verb = e.mode === 'missing' ? 'Embed' : 'Re-embed';
  const parts = [`${verb} ${e.records.toLocaleString('en-US')} records`];
  if (!e.hosted) parts.push('no charge');
  else if (e.cost !== null) parts.push(`about ${amountText(e.cost, e.currency)}`);
  else parts.push('no price');
  if (e.time_basis !== 'none') parts.push(`about ${durationText(e.estimated_seconds)}`);
  return parts.join(' · ');
}

function IndexEstimate({ controller: c, startable }: { readonly controller: MemoryIndexController; readonly startable: boolean }) {
  const e = c.estimate;
  if (e === null) return null;
  return <section className="memoryBank__indexEstimate" aria-label="Index estimate">
    <h3>Estimate: {e.mode} · {e.archive} · <code>{e.model}</code></h3>
    <dl className="memoryBank__indexFacts">
      <div><dt>Records</dt><dd>{estimateTokenBasisText(e)}</dd></div>
      <div><dt>Cost</dt><dd>{estimateCostText(e)}</dd></div>
      <div><dt>Time</dt><dd>{estimateTimeText(e)}</dd></div>
    </dl>
    <div className="memoryBank__actions"><button type="button" onClick={c.confirmStart} disabled={!startable || e.records === 0}>{confirmLabel(e)}</button><button type="button" onClick={c.cancelEstimate}>Cancel</button></div>
  </section>;
}

export function MemoryIndexTools({ controller: c, memory, blocked = false }: { readonly controller: MemoryIndexController; readonly memory: MemoryBankController; readonly blocked?: boolean }) {
  const run = c.status?.run ?? null;
  const active = run !== null && ['queued', 'running', 'stopping'].includes(run.state);
  const canResume = run !== null && !isIndexPreparing(run) && ['stopped', 'interrupted', 'completed_errors'].includes(run.state);
  const starting = c.busy && c.pending !== null && !('action' in c.pending);
  const preparing = isIndexPreparing(run);
  const deleted = run === null ? 0 : (run as typeof run & { readonly deleted?: number }).deleted ?? 0;
  const startable = !blocked && !!memory.database && !memory.dirty && !c.busy && c.pending === null && c.preparationStopPending === null && !active;
  const remaining = run !== null && run.state === 'running' && !preparing ? liveRemainingSeconds(run, Date.now()) : null;
  const state = run === null ? null : stateFor(stateKind(run.state) as Parameters<typeof stateFor>[0]);
  return <section className="memoryBank__index" aria-labelledby="memory-index-heading">
    <div className="memoryBank__cardHeader"><div><h2 id="memory-index-heading">Index maintenance</h2><p className="memoryBank__semanticHelp" title="Embeds saved Palace records only. The run keeps its captured model profile and target revisions while it works.">Embeds saved Palace records only.</p></div><button type="button" onClick={c.refresh} disabled={c.loading || (c.busy && !starting)}>{c.loading ? 'Refreshing…' : 'Refresh'}</button></div>
    <div className="memoryBank__indexControls"><label>Selection mode<select value={c.mode} onChange={(event) => c.setMode(event.target.value as typeof c.mode)} disabled={c.busy || c.pending !== null || active}><option value="missing">Missing</option><option value="repair">Repair</option><option value="all">All records</option></select></label><p>{explain(c.mode)} Archive scope: <strong>{c.archive}</strong>.</p><button type="button" onClick={c.start} disabled={!startable || c.estimating}>{starting ? 'Starting…' : c.estimating ? 'Estimating…' : 'Start index…'}</button></div>
    <IndexEstimate controller={c} startable={startable} />
    {memory.dirty && <p className="memoryBank__notice" title="Save the current draft before starting maintenance. Indexing never embeds unsaved editor text.">Save your draft first. Unsaved text is never embedded.</p>}
    {c.error && <p className="memoryBank__notice memoryBank__notice--error" role="alert"><CodedMessage text={c.error} /></p>}
    {c.notice && <p className="memoryBank__notice" role="status">{c.notice}</p>}
    {c.preparationStopPending && !c.stoppingPreparation && <p className="memoryBank__notice" role="status">The preparation Stop for <code>{c.preparationStopPending.database}</code> has no confirmed outcome. <button type="button" onClick={c.retryPreparationStop}>Retry the same Stop</button> <button type="button" onClick={c.dismissPreparationStop}>Dismiss and refresh</button></p>}
    {c.pending && !c.busy && <p className="memoryBank__notice" role="status">The last index command has no confirmed outcome. <button type="button" onClick={c.retry}>Retry the same command</button></p>}
    {run ? <div className="memoryBank__indexRun"><div className="memoryBank__indexRunHeader">{state && <span aria-hidden="true"><StatusIndicator state={state} showWord={false} /></span>}<strong role="status" aria-live="polite" style={{ color: state?.textColorToken }}>{preparing && run.state === 'queued' ? 'Preparing embedding profile' : stateWord(run.state)}</strong><span className="memoryBank__indexRunIdentity">Run <code>{run.run_id}</code></span></div><dl className="memoryBank__indexFacts"><div><dt>Scope</dt><dd>{run.archive} · {run.mode}</dd></div>{preparing ? <div><dt>Preparation</dt><dd>The profile and records have not been captured yet.</dd></div> : <><div><dt>Progress</dt><dd>{run.succeeded} succeeded · {run.failed} failed · {run.stale} stale · {deleted} deleted · {run.pending} pending of {run.total}</dd></div>{remaining !== null && <div><dt>Remaining</dt><dd>About {durationText(remaining)} at this run's own rate so far.</dd></div>}<div><dt>Attempt / revision</dt><dd>{run.attempt} / {run.revision}</dd></div><div><dt>Profile</dt><dd><code>{run.profile.model}</code> · {run.profile.dimensions} dimensions · digest <code>{run.profile.model_digest}</code> · {run.profile.input_scheme}</dd></div><div><dt>Captured config</dt><dd>revision {run.profile.config_revision}</dd></div></>}{run.current_memory_id !== undefined && <div><dt>Current record</dt><dd>#{run.current_memory_id}</dd></div>}{run.last_error && <div><dt>Last error</dt><dd>{run.last_error}</dd></div>}</dl><div className="memoryBank__actions"><button type="button" onClick={c.stop} disabled={!active || run.state === 'stopping' || c.stoppingPreparation || (!preparing && (c.busy || c.pending !== null))}>{run.state === 'stopping' || c.stoppingPreparation ? 'Stopping…' : 'Stop'}</button><button type="button" onClick={c.resume} disabled={!canResume || c.busy || c.pending !== null}>Resume unfinished</button></div><RunIssues controller={c} run={run} /></div> : c.loading ? <p className="memoryBank__meta">Reading index state for <code>{memory.database || 'the selected database'}</code>…</p> : <p className="memoryBank__meta">No current index run is confirmed for <code>{memory.database || 'the selected database'}</code>.</p>}
  </section>;
}
