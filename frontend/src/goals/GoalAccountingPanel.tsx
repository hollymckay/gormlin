import { useEffect, useState } from 'react';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import type { GoalsClient, GoalScope } from '../bridge/goalsClient';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { CodedMessage } from '../shell/CodedMessage';
import type { GoalAccountingSnapshot, GoalAccountingView, GoalView, UsageCounters } from '../bridge/generated/goals.gen';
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
  return <>
    {rows.length > 0 && <dl className="goals__counters">
      {rows.map(([key, name]) => <div key={key}><dt>{name}</dt><dd>{(value[key] as number).toLocaleString()}</dd></div>)}
    </dl>}
    {coverage === 'partial' && <p>Incomplete: not every request is counted.</p>}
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

// A list read may already be in flight when the disclosure opens. Keep the
// exact result on ties, but let newer pushed observations update live usage.
function latestUsage(detail: GoalView, listed: GoalView): GoalView {
  if (listed.revision !== detail.revision) return listed.revision > detail.revision ? listed : detail;
  if (listed.completion_accounting.length !== detail.completion_accounting.length) {
    return listed.completion_accounting.length > detail.completion_accounting.length ? listed : detail;
  }
  const newer = Date.parse(listed.updated_at) - Date.parse(detail.updated_at);
  if (newer) return newer > 0 ? listed : detail;
  return listed.accounting && detail.accounting && Date.parse(listed.accounting.observed_at) > Date.parse(detail.accounting.observed_at)
    ? listed : detail;
}

type Props = { readonly ready: boolean; readonly client: GoalsClient; readonly scope: GoalScope; readonly goal: GoalView };

export function GoalAccountingPanel({ ready, client, scope, goal }: Props) {
  const [result, setResult] = useState<{ detail: GoalView } | { error: string } | null>(null);
  const [open, setOpen] = useState(false);
  const { conversation_id, standing_agent_id } = scope;
  const goalId = goal.goal_id;

  // Chat-only readiness has the saved store but no accounting owner. An
  // already open disclosure starts its exact read on the full-ready upgrade.
  useEffect(() => {
    setResult(null);
    if (!open || !ready) return;
    let current = true;
    const refresh = async () => {
      const scope = { conversation_id, standing_agent_id };
      try {
        const reply = await client.readGoals(scope, { goalId, projection: 'detail', allPages: false });
        if (!current) return;
        const detail = reply.goals[0];
        if (reply.projection !== 'detail' || reply.goals.length !== 1 || detail.goal_id !== goalId || detail.target.standing_agent_id !== scope.standing_agent_id) {
          throw new Error('No matching goal detail was returned.');
        }
        setResult({ detail });
        reportActiveUIEvent({ level: 'debug', event: 'goals.usage.opened', surface: 'shell', conversation_id: scope.conversation_id,
          fields: { goal_id: goalId, goal_revision: detail.revision, snapshots: detail.completion_accounting.length } });
      } catch (reason) {
        if (!current) return;
        const cause = bridgeFailureText(reason);
        setResult({ error: cause });
        reportActiveUIEvent({ level: 'warn', event: 'goals.read.failed', surface: 'shell', conversation_id: scope.conversation_id, cause,
          fields: { goal_id: goalId, read: 'usage and spend', recovery: 'reopen usage and spend' } });
      }
    };
    void refresh();
    return () => { current = false; };
  }, [client, open, ready, conversation_id, standing_agent_id, goalId]);

  return <details className="goals__accounting" onToggle={(event) => setOpen(event.currentTarget.open)}>
    <summary>Usage and spend</summary>
    {!ready || !result ? <p role="status">Loading usage and spend…</p>
      : 'error' in result ? <p className="goals__error" role="alert">Could not refresh usage. <CodedMessage text={result.error} /> Close and reopen to retry.</p>
      : <Usage goal={latestUsage(result.detail, goal)} />}
  </details>;
}

function Usage({ goal }: { readonly goal: GoalView }) {
  const { accounting: live, completion_accounting: snapshots } = goal;
  if (!live && !snapshots.length) return <p>No usage reported for this goal.</p>;
  const roles = live?.role_totals ?? [];
  return <>
    {live && <>
      {live.elapsed_seconds != null && <p>Elapsed time: {live.elapsed_seconds} seconds</p>}
      {live.coverage === 'unavailable' && <p>Usage unavailable{live.reason ? `: ${live.reason}` : ''}.</p>}
      <Counters value={live.counters} coverage={live.coverage} />
      {roles.length > 1 && <ul className="goals__accounting-list">{roles.map((role) => <li key={role.work_role}>
        <strong>{role.work_role}</strong><Counters value={role.counters} coverage={role.coverage} />
      </li>)}</ul>}
      <Spend accounting={live} />
    </>}
    {snapshots.map((snapshot) => <Snapshot key={snapshot.snapshot_id} value={snapshot} />)}
  </>;
}
