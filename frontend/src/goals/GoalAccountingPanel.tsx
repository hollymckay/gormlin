import type { GoalAccountingSnapshot, GoalAccountingView, UsageCounters } from '../bridge/generated/goals.gen';
import { hasOllamaVendor, OLLAMA_RATE_PROVENANCE } from '../usage/usageOllamaProvenance';

/* The goal's usage and money: token totals, spend, and the totals frozen at
 * completion. Attempt, route, receipt and snapshot identities are host
 * bookkeeping and stay in the host's records; a figure the host did not
 * report is left out rather than named. */

const spendName: Record<string, string> = {
  api_equivalent: 'API-equivalent estimate',
  estimated_api_cost: 'Estimated API cost',
  actual_billed_cost: 'Actual billed cost',
};

const counterRows: readonly (readonly [keyof UsageCounters, string])[] = [
  ['total_tokens', 'Total tokens'], ['input_tokens', 'Input'], ['output_tokens', 'Output'],
  ['cache_read_tokens', 'Cache read'], ['cache_write_tokens', 'Cache write'], ['reasoning_tokens', 'Reasoning'],
];

function Counters({ value, coverage }: { readonly value: UsageCounters; readonly coverage: string }) {
  const rows = counterRows.filter(([key]) => value[key] !== null && value[key] !== undefined);
  if (rows.length === 0) return null;
  return <>
    <dl className="goals__counters">
      {rows.map(([key, name]) => <div key={key}><dt>{name}</dt><dd>{(value[key] as number).toLocaleString()}</dd></div>)}
    </dl>
    {coverage !== 'complete' && <p>Incomplete: not every request is counted.</p>}
  </>;
}

function Spend({ accounting }: { readonly accounting: GoalAccountingView }) {
  const entries = accounting.spend.filter((entry) => entry.amount != null || entry.valued_subtotal != null);
  if (!entries.length) return null;
  return <ul className="goals__accounting-list">{entries.map((entry, index) => <li key={`${entry.kind}:${entry.currency ?? ''}:${index}`}>
    <strong>{spendName[entry.kind] ?? entry.kind}</strong>: {entry.amount ?? entry.valued_subtotal} {entry.currency ?? ''}
    {entry.amount == null && <span> · incomplete, some requests have no full price</span>}
    {entry.kind === 'estimated_api_cost' && hasOllamaVendor(entry.vendor_ids ?? []) && <span> · {OLLAMA_RATE_PROVENANCE}</span>}
  </li>)}</ul>;
}

function Snapshot({ value }: { readonly value: GoalAccountingSnapshot }) {
  return <section className="goals__snapshot">
    <h4>At completion, {new Date(value.created_at).toLocaleString()}</h4>
    <Counters value={value.accounting.counters} coverage={value.accounting.coverage} />
    <Spend accounting={value.accounting} />
  </section>;
}

export function GoalAccountingPanel({ live, snapshots }: { readonly live?: GoalAccountingView; readonly snapshots: readonly GoalAccountingSnapshot[]; readonly unallocated?: readonly string[] }) {
  if (!live && snapshots.length === 0) return null;
  const roles = live?.role_totals ?? [];
  return <details className="goals__accounting">
    <summary>Usage and spend</summary>
    {live && <>
      {live.elapsed_seconds != null && <p>Elapsed time: {live.elapsed_seconds} seconds</p>}
      <Counters value={live.counters} coverage={live.coverage} />
      {roles.length > 1 && <ul className="goals__accounting-list">{roles.map((role) => <li key={role.work_role}>
        <strong>{role.work_role}</strong><Counters value={role.counters} coverage={role.coverage} />
      </li>)}</ul>}
      <Spend accounting={live} />
    </>}
    {snapshots.map((snapshot) => <Snapshot key={snapshot.snapshot_id} value={snapshot} />)}
  </details>;
}
