import type { ReactElement } from 'react';
import type { UsageAttemptView, UsageBindingMetadata, UsageBucket, UsageCounters, UsageTotals } from '../bridge/generated/usage.gen';
import type { UsageSummaryView } from './usageClient';
import './usageDashboard.css';
import { UsageTable } from './UsageTables';
import { tokenCount, tokenCountLabel, tokenLowerBound } from './usageTokenDisplay';
import { UsageLanes } from './UsageLanes';
import { contextMeasurementText } from './contextMeasurementText';
import { UsageValuationPanel } from './UsageValuation';
import { windowCostText } from './windowCostText';
import { AccountAllowances } from './AccountAllowances';
import { BillingEvidence } from './BillingEvidence';
import type { BillingReportPageClient } from './billingReportClient';
import { hasOllamaEstimate, OLLAMA_RATE_PROVENANCE } from './usageOllamaProvenance';

const empty = 'not reported';
const numberText = (value: number | null): string => value === null ? 'not reported' : value.toLocaleString();
const compactText = tokenCount;
const shortId = (value: string): string => value.length > 8 ? `${value.slice(0, 8)}…` : value;
const text = (value: string | null | undefined): string => value === null || value === undefined || value === '' ? empty : value;
const dateText = (value: string | null): string => {
  if (value === null || value === '') return empty;
  const date = new Date(value); return Number.isNaN(date.valueOf()) ? value : date.toLocaleString();
};
const utcText = (value: string): string => {
  const date = new Date(value); return Number.isNaN(date.valueOf()) ? value : date.toISOString();
};
const countersLabel = (value: UsageCounters): string => `input ${numberText(value.input_tokens)}, output ${numberText(value.output_tokens)}, cache read ${numberText(value.cache_read_tokens)}, cache write ${numberText(value.cache_write_tokens)}, reasoning ${numberText(value.reasoning_tokens)}, total ${numberText(value.total_tokens)}`;
const totalsLabel = (value: UsageTotals): string => `${value.attempts} attempts · ${value.complete_attempts} complete · ${value.partial_attempts} partial · ${value.unobserved_attempts} unobserved`;

function tokenCoverageText(value: UsageTotals): string {
  const coverage = value.token_coverage;
  if (!coverage) return '';
  const gaps = [];
  if (coverage.input_gap_attempts) gaps.push(`Input has missing final counts for ${coverage.input_gap_attempts} request(s).`);
  if (coverage.output_gap_attempts) gaps.push(`Output has missing final counts for ${coverage.output_gap_attempts} request(s).`);
  if (coverage.pending_attempts) gaps.push(`${coverage.pending_attempts} request(s) are still in progress.`);
  return gaps.length ? gaps.join(' ') : 'Input and output counts are complete for this scope.';
}

function CounterList({ totals }: { readonly totals: UsageTotals }): ReactElement {
  const counters = totals.counters;
  return <dl className="usageDashboard__counters">
    <div><dt>Input</dt><dd aria-label={`Input tokens: ${tokenCountLabel(counters.input_tokens, tokenLowerBound(totals, 'input'))}`}>{compactText(counters.input_tokens, tokenLowerBound(totals, 'input'))}</dd></div>
    <div><dt>Output</dt><dd aria-label={`Output tokens: ${tokenCountLabel(counters.output_tokens, tokenLowerBound(totals, 'output'))}`}>{compactText(counters.output_tokens, tokenLowerBound(totals, 'output'))}</dd></div>
    <div><dt>Cache read</dt><dd aria-label={`Cache read tokens: ${numberText(counters.cache_read_tokens)}`}>{compactText(counters.cache_read_tokens)}</dd></div>
    <div><dt>Cache write</dt><dd aria-label={`Cache write tokens: ${numberText(counters.cache_write_tokens)}`}>{compactText(counters.cache_write_tokens)}</dd></div>
    <div><dt>Reasoning</dt><dd aria-label={`Reasoning tokens: ${numberText(counters.reasoning_tokens)}`}>{compactText(counters.reasoning_tokens)}</dd></div>
    <div><dt>Total</dt><dd aria-label={`Total tokens: ${tokenCountLabel(counters.total_tokens, tokenLowerBound(totals, 'total'))}`}>{compactText(counters.total_tokens, tokenLowerBound(totals, 'total'))}</dd></div>
  </dl>;
}

function BucketDetails({ bucket }: { readonly bucket: UsageBucket }): ReactElement {
  return <details className="usageDashboard__bucket"><summary>{text(bucket.vendor_id)} · {text(bucket.vendor_model_id)} · {totalsLabel(bucket.totals)}</summary>
    <dl className="usageDashboard__bucketFields">
      <div><dt>Account</dt><dd>{text(bucket.account_label)} · <code>{bucket.account_id}</code></dd></div>
      <div><dt>Route</dt><dd><code>{bucket.route_type_id}</code> · <code>{bucket.route_instance_id}</code> · generation {bucket.route_generation}</dd></div>
      <div><dt>Binding</dt><dd><code>{bucket.model_binding_id}</code></dd></div>
      <div><dt>Configured lane</dt><dd>{text(bucket.billing_lane_id)} · intended {text(bucket.intended_class)}</dd></div>
      <div><dt>Observed billing</dt><dd>{text(bucket.observed_billing_classification)} · evidence {text(bucket.billing_evidence_class)}</dd></div>
      <div><dt>Counters</dt><dd>{countersLabel(bucket.totals.counters)}</dd></div>
    </dl>
  </details>;
}

function GroupEvidence({ label, groups }: { readonly label: string; readonly groups: readonly { id: string; totals: UsageTotals; buckets: readonly UsageBucket[] }[] }): ReactElement {
  const groupName = (group: { id: string; buckets: readonly UsageBucket[] }): string => {
    const ollama = group.id.toLowerCase() === 'ollama' || group.id.toLowerCase() === 'vendor-ollama'
      || group.buckets.some((bucket) => bucket.vendor_id.toLowerCase() === 'ollama' || bucket.vendor_id.toLowerCase() === 'vendor-ollama');
    return label === 'Providers' && ollama ? 'Ollama' : group.id || (label === 'Agents' ? '(direct)' : 'Unattributed');
  };
  return <section className="usageDashboard__groupEvidence" aria-label={`${label} attribution evidence`}><h4>{label}</h4>
    {groups.length === 0 ? <p className="usageDashboard__empty">No {label.toLowerCase()} groups in this scope.</p> : groups.map((group) => <div key={`${label}:${group.id}`}><h5>{groupName(group)}</h5><p>{group.totals.attempts} attempts · {group.totals.unmarked_calls} unmarked dispatches · grouped billing total unavailable</p>{group.buckets.map((bucket, index) => <BucketDetails key={`${group.id}:${bucket.model_binding_id}:${index}`} bucket={bucket} />)}</div>)}
  </section>;
}

function Attempts({ attempts }: { readonly attempts: readonly UsageAttemptView[] }): ReactElement {
  return <section className="usageDashboard__section" aria-labelledby="usage-attempt-evidence"><h3 id="usage-attempt-evidence">Evidence and attempts</h3>
    {attempts.length === 0 ? <p className="usageDashboard__empty">No attempt evidence in this page.</p> : <div className="usageDashboard__attempts">{attempts.map((attempt) => <details className="usageDashboard__attempt" key={attempt.attribution.attempt_id}><summary><code>{shortId(attempt.attribution.attempt_id)}</code> · {attempt.outcome} · {attempt.coverage}{attempt.attribution.requested_by ? ` · run for the MCP server “${attempt.attribution.requested_by}”` : ''}</summary><dl className="usageDashboard__bucketFields"><div><dt>Operation</dt><dd><code>{attempt.attribution.operation_id}</code></dd></div><div><dt>Receipt</dt><dd><code>{text(attempt.receipt_id)}</code></dd></div><div><dt>Native continuation</dt><dd>Planned: {text(attempt.attribution.native_context_mode)} · Effective: {attempt.native_continuation ? `${attempt.native_continuation.mode} — ${text(attempt.native_continuation.reason)}` : 'not observed'}</dd></div><div><dt>Evidence</dt><dd>{attempt.evidence_count} observation(s)</dd></div><div><dt>Coverage</dt><dd>{text(attempt.reason)}</dd></div><div><dt>Last observed</dt><dd>{dateText(attempt.last_observed_at)} · {text(attempt.last_source)}</dd></div><div><dt>Counters</dt><dd>{countersLabel(attempt.counters)}</dd></div></dl></details>)}</div>}
  </section>;
}

export interface UsageDashboardProps { readonly reply: UsageSummaryView; readonly selectedDateLabel: string; readonly billingReportClient?: BillingReportPageClient; }

export function UsageDashboard({ reply, selectedDateLabel, billingReportClient }: UsageDashboardProps): ReactElement {
  const totals = reply.totals;
  const costText = windowCostText(reply);
  const ollamaSpend = hasOllamaEstimate(reply.window_valuation);
  const liveMetadata: UsageBindingMetadata | null = reply.live.selected_metadata;
  const cost = { valuation: reply.window_valuation, reason: reply.window_valuation_reason };
  const contextText = contextMeasurementText(reply.context_window);
  const contextMeasured = reply.context_window.status === 'observed' || reply.context_window.status === 'estimated';
  return <div className="usageDashboard" aria-label="Usage details">
    {reply.unavailable_attempts ? <p role="status">All usage totals below are lower bounds (at least the amounts shown): {reply.unavailable_attempts} request record(s) could not be read.</p> : null}
    <div className="usageDashboard__cards">
      <article className="usageDashboard__card"><h3>Tokens {selectedDateLabel.toLowerCase()}</h3><strong aria-label={`Known token total: ${tokenCountLabel(totals.counters.total_tokens, tokenLowerBound(totals, 'total'))}; ${totalsLabel(totals)}`}>{compactText(totals.counters.total_tokens, tokenLowerBound(totals, 'total'))}</strong></article>
      <article className="usageDashboard__card usageDashboard__card--cost"><h3>Cost {selectedDateLabel.toLowerCase()}</h3><strong className={costText.length > 16 ? 'usageDashboard__costStatus' : undefined} aria-label={`Estimated API cost ${costText}${ollamaSpend ? `; ${OLLAMA_RATE_PROVENANCE}` : ''}`}>{costText}</strong><span>Estimate, not a provider charge.</span>{ollamaSpend && <span>{OLLAMA_RATE_PROVENANCE}</span>}</article>
      <article className="usageDashboard__card"><h3>Active sessions</h3><strong aria-label={`Active sessions: ${numberText(reply.live.active_sessions)}`}>{compactText(reply.live.active_sessions)}</strong></article>
    </div>
    {contextMeasured ? <p className="usageDashboard__explanation">{contextText}</p> : null}
    <UsageLanes lanes={reply.lanes} totalTokens={totals.counters.total_tokens} cost={cost} details={(group) => group.buckets.map((bucket, i) => <BucketDetails key={i} bucket={bucket} />)} />
    <AccountAllowances accounts={reply.allowances} />
    <UsageTable kind="provider" groups={reply.providers} cost={cost} planCredits={reply.plan_credits} planCreditReason={reply.plan_credit_reason} />
    <UsageTable kind="agent" groups={reply.agents} totalTokens={totals.counters.total_tokens} cost={cost} />
    <UsageTable kind="session" groups={reply.sessions} cost={cost} />
    <UsageValuationPanel valuation={reply.valuation} valuationReason={reply.valuation_reason}
      windowValuation={reply.window_valuation} windowValuationReason={reply.window_valuation_reason}
      shownAttemptCount={reply.attempts.length} hasMorePages={reply.next_cursor !== ''} />
    <details className="usageDashboard__scope"><summary>Observation and accounting details</summary><div><span>{selectedDateLabel}</span><span>Resolved {reply.calendar_date || 'explicit UTC range'} · {reply.calendar_timezone || 'UTC'}</span><span>Host timezone {text(reply.timezone)}</span><span>As of {dateText(reply.as_of)}</span><span>Projection revision {reply.revision}</span><details><summary>Exact UTC bounds</summary><code>{utcText(reply.window_start)} → {utcText(reply.window_end)}</code></details></div><CounterList totals={totals} /><p>{totalsLabel(totals)} · {numberText(reply.live.active_operations)} active operations on this host</p><p className="usageDashboard__explanation">{tokenCoverageText(totals)} Cache tokens are included in input, and reasoning tokens in output, so neither is added twice.</p><GroupEvidence label="Providers" groups={reply.providers} /><GroupEvidence label="Agents" groups={reply.agents} /><GroupEvidence label="Sessions" groups={reply.sessions} /><BillingEvidence billing={reply.billing} client={billingReportClient} /></details>
    <details className="usageDashboard__section"><summary>Selected binding</summary><dl className="usageDashboard__where"><div><dt>Configured lane</dt><dd>{text(liveMetadata?.billing_lane_id)} · intended {text(liveMetadata?.intended_class)}</dd></div><div><dt>Observed billing</dt><dd>unavailable unless the host supplies billing evidence</dd></div><div><dt>Selected binding</dt><dd>{reply.live.selected_binding ? <code>{reply.live.selected_binding.model_binding_id}</code> : 'none'}</dd></div></dl></details>
    <details className="usageDashboard__evidence"><summary>Evidence and attempts</summary><Attempts attempts={reply.attempts} /></details>
  </div>;
}

export default UsageDashboard;
