import type { GoalView } from '../bridge/generated/goals.gen';
import { hasOllamaVendor, OLLAMA_RATE_PROVENANCE } from '../usage/usageOllamaProvenance';

type Decimal = { readonly whole: string; readonly fraction: string };

function parseDecimal(value: string): Decimal | null {
  const match = /^(\d+)(?:\.(\d+))?$/.exec(value);
  return match ? { whole: match[1], fraction: match[2] ?? '' } : null;
}

/** A decimal count with its whole part grouped the way the viewer's locale groups numbers; anything else is shown as it came. */
export function groupDigits(value: string): string {
  const parsed = parseDecimal(value);
  if (!parsed) return value;
  const whole = BigInt(parsed.whole).toLocaleString();
  return parsed.fraction ? `${whole}.${parsed.fraction}` : whole;
}

/** limit − observed as an exact decimal; null when either is not a plain decimal or the limit is already passed. */
export function subtractDecimal(limit: string, observed: string): string | null {
  const left = parseDecimal(limit);
  const right = parseDecimal(observed);
  if (!left || !right) return null;
  const precision = Math.max(left.fraction.length, right.fraction.length);
  const scale = 10n ** BigInt(precision);
  const units = (value: Decimal) => BigInt(value.whole) * scale + BigInt(value.fraction.padEnd(precision, '0') || '0');
  const remaining = units(left) - units(right);
  if (remaining < 0n) return null;
  const whole = remaining / scale;
  const fraction = (remaining % scale).toString().padStart(precision, '0').replace(/0+$/, '');
  return fraction ? `${whole}.${fraction}` : whole.toString();
}

const plural = (count: number, one: string, many: string) => `${count.toLocaleString()} ${count === 1 ? one : many}`;

/**
 * One line per budget, as a person reads it: what is used of the limit, what
 * is left, and what the count leaves out or has not reached yet. A token
 * budget counts tokens not read from cache, so the line says what was left out.
 */
export function budgetSummary(goal: GoalView): string {
  const budgets = goal.spec.budgets ?? [];
  if (budgets.length === 0) return 'No budget selected';
  return budgets.map((budget) => {
    const tokens = budget.kind === 'observed_tokens';
    const limit = `${groupDigits(budget.limit)} ${budget.unit}`;
    const observation = goal.budget_observations.find((item) => item.budget_id === budget.budget_id);
    if (!observation) return `Limit ${limit} · not measured yet`;
    const parts: string[] = [];
    const amount = observation.observed_value ?? null;
    if (amount === null) parts.push(`Limit ${limit} · not measured`);
    else parts.push(tokens ? `${groupDigits(amount)} of ${limit} used` : `${groupDigits(amount)} ${observation.unit} of ${groupDigits(budget.limit)}`);
    const left = amount !== null && observation.state === 'within_limit' && observation.unit === budget.unit ? subtractDecimal(budget.limit, amount) : null;
    if (left !== null) parts.push(`${observation.coverage === 'complete' ? '' : 'at most '}${groupDigits(left)}${tokens ? '' : ` ${budget.unit}`} left`);
    if (tokens && observation.cache_read_excluded && observation.cache_read_excluded !== '0') parts.push(`${groupDigits(observation.cache_read_excluded)} read from cache, not counted`);
    const waiting = observation.requests_without_counters ?? 0;
    // A request without counters has no price either, so a spend budget's reason counts it.
    if (waiting > 0 && (tokens || !observation.reason)) parts.push(`${plural(waiting, 'request', 'requests')} not counted yet`);
    else if (observation.reason) parts.push(observation.reason);
    else if (observation.coverage !== 'complete' && amount !== null) parts.push('count incomplete');
    if (budget.basis === 'estimated_api_cost' && amount !== null && hasOllamaVendor(observation.vendor_ids ?? [])) parts.push(OLLAMA_RATE_PROVENANCE);
    return parts.join(' · ');
  }).join('; ');
}
