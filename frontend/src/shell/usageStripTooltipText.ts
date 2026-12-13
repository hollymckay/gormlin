import type { ContextCompactionSettings } from '../bridge/configClient';
import type { ContextWindowMeasurement } from '../bridge/generated/usage.gen';
import { contextPercentEstimated, plannedWindowText } from '../usage/contextProvenance';
import { nextRequestEstimateText, windowScopeText, windowUnknownText } from '../usage/contextWindowScopeText';

function tokenCount(value: number | null | undefined): string | undefined {
  return value === null || value === undefined || !Number.isFinite(value)
    ? undefined
    : Math.trunc(value).toLocaleString();
}

function percentage(value: number | null | undefined): string | undefined {
  if (value === null || value === undefined || !Number.isFinite(value)) return undefined;
  return `${Number((value * 100).toFixed(2)).toLocaleString()}%`;
}

export interface ContextStripTooltipOptions {
  readonly measurement?: ContextWindowMeasurement;
  readonly settings?: ContextCompactionSettings;
  readonly settingsAvailable: boolean;
  readonly noRequest?: boolean;
  readonly startupZero?: boolean;
  readonly selectionMismatch?: boolean;
  readonly stale?: boolean;
  readonly pending?: boolean;
  readonly asOf?: string | null;
  /** The host's reason when its reading for this selection has neither count nor window. */
  readonly unavailableReason?: string;
  /** The word the face shows when there is no reading at all (reading, no chat, host not ready). */
  readonly fallback?: string;
}

const fallbackText: Readonly<Record<string, string>> = {
  reading: 'Reading the context for this conversation and model.',
  'no chat': 'No conversation is selected, so there is no context to measure.',
  'host not ready': 'The host is not ready yet, so the context cannot be read.',
};

export function contextStripTooltipText(options: ContextStripTooltipOptions): string {
  const { measurement, settings, settingsAvailable } = options;
  const used = tokenCount(measurement?.input_tokens);
  const window = tokenCount(measurement?.window_tokens);
  const reserve = tokenCount(measurement?.reserve_tokens);
  const usable = tokenCount(measurement?.usable_tokens);
  const percent = measurement?.input_tokens !== null && measurement?.input_tokens !== undefined
    && measurement.usable_tokens !== null && measurement.usable_tokens > 0
    ? percentage(measurement.input_tokens / measurement.usable_tokens) : undefined;
  const parts: string[] = [];
  const scope = windowScopeText(measurement);
  if (scope) parts.push(scope);
  const unknown = windowUnknownText(measurement);

  if (!measurement && options.fallback && fallbackText[options.fallback]) {
    parts.push(fallbackText[options.fallback]);
  } else if (options.startupZero) {
    parts.push('This new conversation has no completed provider request yet. The displayed zero means no usage has been measured; it does not include a count of the system instructions or tools.');
  } else if (options.noRequest) {
    parts.push('No provider request has completed in this conversation yet, so there is no measured context count.');
  } else if (options.selectionMismatch) {
    parts.push('There is no context reading for the selected conversation and model. The previous reading belongs to a different selection.');
  } else if (used && usable && percent) {
    parts.push(`Context: ${used} of ${usable} usable tokens for ${measurement?.window_scope ? 'that model' : 'this model'} (${contextPercentEstimated(measurement) ? 'estimated ' : ''}${percent}).`);
  } else if (unknown) {
    parts.push(unknown);
  } else if (options.unavailableReason) {
    parts.push('The host has no context reading for this selection.');
  } else {
    parts.push('The context percentage is unavailable because the host does not have both a complete input count and a usable context limit.');
  }

  if (window && reserve && usable) {
    parts.push(`The context window used for this budget is ${window} tokens. The reserve is ${reserve} tokens: ${window} − ${reserve} = ${usable} usable tokens.`);
  }

  if (measurement) {
    const planned = plannedWindowText(measurement);
    if (planned) parts.push(planned);
  }
  const nextEstimate = nextRequestEstimateText(measurement);
  if (nextEstimate) {
    parts.push(nextEstimate);
  } else if (measurement?.status === 'estimated') {
    parts.push('This is an estimate from an earlier request because the selected model has no matching usage measurement; actual input for this model is missing.');
  } else if (used) {
    parts.push('The input count is what the host measured for the latest completed provider request. It can include the system prompt, tool definitions, and conversation so far; the host receives one combined count and cannot split those parts out.');
  }

  // A failed refresh or a running request leaves the last reading shown; neither is narrated here.
  if (settingsAvailable && settings) {
    parts.push(`With the current settings, the context meter's advisory mark is ${percentage(settings.warn_at)} of usable context. Automatic summarizing starts only after usage goes above ${percentage(settings.hard_at)} of usable context.`);
  }
  return parts.join(' ');
}

export interface TodayStripTooltipOptions {
  readonly input?: number;
  readonly output?: number;
  readonly inputMissingAttempts?: number;
  readonly outputMissingAttempts?: number;
  readonly cost?: string;
  readonly pricedAttempts?: number;
  readonly unpricedAttempts?: number;
  /** From the host's window valuation; undefined when no valuation was read. */
  readonly apiAttempts?: number;
  readonly subscriptionAttempts?: number;
  /** Every provider request today, priced or not. */
  readonly totalAttempts?: number;
  readonly stale?: boolean;
  readonly asOf?: string | null;
}

/** A day with no metered API request has no API spend to price, which is not a pricing failure. */
function noApiSpendText(options: TodayStripTooltipOptions): string {
  const total = options.totalAttempts ?? 0;
  const subscription = Math.min(options.subscriptionAttempts ?? 0, total);
  const other = total - subscription;
  const split = other === 0 ? `${total === 1 ? 'It' : `All ${total}`} ran on a subscription plan, which has no per-request price.`
    : subscription > 0 ? `${subscription} ran on a subscription plan, which has no per-request price; the other ${other} used a local model or never reached a provider.`
      : `${total === 1 ? 'It' : 'They'} used a local model or never reached a provider.`;
  return `None of today's ${total} provider ${total === 1 ? 'request' : 'requests'} used a metered API account. ${split}`;
}

export function todayStripTooltipText(options: TodayStripTooltipOptions): string {
  const input = tokenCount(options.input);
  const output = tokenCount(options.output);
  const inputMissing = options.inputMissingAttempts ?? 0;
  const outputMissing = options.outputMissingAttempts ?? 0;
  const parts = [
    `Today follows this Gormlin host's local calendar day. These totals cover all conversations and provider accounts on this host, not only the selected chat.`,
    input ? `Input: ${input}${inputMissing > 0 ? ` (at least; ${inputMissing} requests had no input count)` : ''}.` : '',
    output ? `Output: ${output}${outputMissing > 0 ? ` (at least; ${outputMissing} requests had no output count)` : ''}.` : '',
  ].filter(Boolean);

  const priced = options.pricedAttempts ?? 0;
  const unpriced = options.unpricedAttempts ?? 0;
  // Cost text is "<face>; <detail>" (usageStripValues.todayCost).
  const [face = '', ...rest] = (options.cost ?? '').split(';').map((part) => part.trim());
  const detail = rest.filter((part) => !/^\d+\s+unpriced$/i.test(part)).join('; ');
  // No metered API request today: which lanes today's requests ran on instead, counted from the host's per-model rows.
  const noApi = options.apiAttempts === 0 && (options.totalAttempts ?? 0) > 0 ? noApiSpendText(options) : '';
  if (priced > 0) {
    parts.push(`Spend is shown as ${face || 'an estimated amount'}. It is an estimate for ${priced} priced API requests${unpriced > 0 ? `; ${unpriced} requests had no available price` : ''}, not a confirmed billed amount.${detail ? ` Also: ${detail}.` : ''}`);
  } else if (face === 'unpriced') {
    parts.push(`Spend is unpriced: ${detail || 'no supported API price is available for today’s metered usage'}. Unpriced does not mean free or $0.00.`);
  } else if (face === 'subscription') {
    parts.push(`Spend: subscription. ${detail ? `${detail[0].toUpperCase()}${detail.slice(1)}.` : 'Today’s usage was on subscription lanes.'} A subscription is paid by its plan, not per request.${noApi ? ` ${noApi}` : ''}`);
  } else if (face === '$0.00') {
    parts.push(`Spend: $0.00. No metered request ran today.${noApi ? ` ${noApi}` : ''}`);
  } else if (face) {
    parts.push(`Spend: ${face}${detail ? ` (${detail})` : ''}.`);
  }
  return parts.join(' ');
}

export function laneStripTooltipText(lane?: string, account?: string, billingLane?: string): string {
  if (!lane || !account || !billingLane) return lane ? `${lane} is the configured payer lane for this chat.` : '';
  return `${lane} is the configured payer lane for this chat, using the ${billingLane} billing lane on the ${account} account. This describes the selected setup; it does not confirm what has been billed.`;
}

export function usageDetailTooltipText(todayTooltip: string, ready: boolean): string {
  const readyText = ready
    ? 'Usage detail opens the fuller usage view, with breakdowns by provider, agent, and conversation, plus date and account filters.'
    : 'When the host is connected, Usage detail opens the fuller usage view, with breakdowns by provider, agent, and conversation.';
  return `${readyText} ${todayTooltip}`;
}
