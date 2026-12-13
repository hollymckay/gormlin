import type { CompatDialectName, CompatDialectState, CompatDialectView } from '../bridge/generated/providers.gen';

/** Words for the OpenAI-compatible host UI. Pure data and small functions; no rendering. */
export const PRICE_SOURCE_WORDS: Readonly<Record<string, string>> = {
  listing: 'Host price list', operator: 'Typed price', unpriced: 'No price', published: 'Published pricing page',
};
export const priceSourceWord = (source: string): string => PRICE_SOURCE_WORDS[source] ?? source;

/** An account's price in words: the source, and the typed price when there is one. */
export function priceFactText(source: string, input?: string, output?: string): string {
  return source === 'operator' && input !== undefined && output !== undefined
    ? `${priceSourceWord(source)}: ${input} in, ${output} out (dollars per million tokens)` : priceSourceWord(source);
}

/** The account row's warning for a host that is not on this computer and has no price. */
export const PRICE_MISSING_WARNING = 'This host has no price, so its spending is not measured and a money ceiling holds its requests.';

export const DIALECT_FIELD_WORDS: Readonly<Record<CompatDialectName, string>> = {
  model_listing: 'Model listing', tool_calling: 'Tool calling', stream_usage: 'Streamed usage',
  reasoning_field: 'Reasoning field', token_limit_param: 'Token limit parameter', require_parameters: 'Require parameters',
};
export const DIALECT_STATE_WORDS: Readonly<Record<CompatDialectState, string>> = {
  declared: 'Declared', observed: 'Observed', unknown: 'Unknown - assumed OpenAI Chat Completions shape',
};

/** Unknown is a plain fact, not a fault: it carries no value and no failure styling. */
export function dialectCell(view: CompatDialectView): { readonly state: string; readonly value: string } {
  if (view.name === 'tool_calling' && view.state === 'observed') {
    return { state: 'Prior model observation', value: `${view.value ?? 'unknown'} (not a host-wide limit)` };
  }
  if (view.name === 'stream_usage' && view.state === 'observed' && view.value === 'always') {
    return { state: 'Prior requested-usage observation', value: 'Unsolicited usage unproven; include_usage is still requested' };
  }
  return { state: DIALECT_STATE_WORDS[view.state], value: view.state === 'unknown' ? '' : view.value ?? '' };
}
/** True when the stored dialect says nothing but unknown. */
export const dialectAllUnknown = (dialect: readonly CompatDialectView[]): boolean => dialect.every((d) => d.state === 'unknown');

const HOST_CAUSES: readonly (readonly [RegExp, string])[] = [
  [/credential_rejected/, 'The host rejected this key'],
  [/credential_unavailable/, 'Gormlin could not read the stored key'],
  [/payment_required/, 'The host says this account needs payment or credit before it can be used'],
  [/rate_limited/, 'The host is rate limiting this key; try again shortly'],
  [/provider_unavailable/, 'The host could not be reached or is unavailable'],
  [/inventory_invalid/, 'The host answered, but its model list was not in a shape Gormlin can read'],
  [/inventory_too_large/, 'The host’s model list is larger than Gormlin reads'],
  [/listing_not_supported/, 'The host does not offer a model list'],
  [/tools_unsupported/, 'The host refused tool calling for this model'],
  [/stream_invalid/, 'The host answered, but sent no readable streamed reply'],
  [/stream_terminal_missing/, 'The stream ended without its completion marker'],
  [/stream_provider_error/, 'The stream reported a provider error'],
  [/stream_read_failed/, 'Reading the stream failed'],
  [/stream_too_large/, 'The stream exceeded the probe size limit'],
  [/stream_usage_invalid/, 'The stream contained invalid numeric usage'],
  [/usage_capture_failed/, 'Usage observations could not all be recorded'],
  [/usage_finalization_failed/, 'Final usage durability is uncertain'],
  [/usage_admission_failed|usage_owner_unavailable/, 'Usage admission was unavailable; the request was not sent'],
  [/usage_effect_refused|usage_dispatch_refused/, 'The dispatch guard refused this request before provider contact'],
  [/probe_http_rejected/, 'The host rejected this request; its HTTP status is shown below'],
  [/probe_request_limit/, 'The selected request ceiling was reached'],
  [/probe_time_limit/, 'The selected time ceiling was reached'],
  [/probe_money_limit/, 'The selected money ceiling was reached'],
  [/request_timeout/, 'The host did not answer in time'],
  [/request_cancelled/, 'The request was cancelled'],
];

/** The compatinfo probe steps in words. */
export const PROBE_STEP_WORDS: Readonly<Record<string, string>> = { model_listing: 'Model list', chat_stream: 'Test chat' };
/** The host cause in words; the raw cause is kept only when it is not one of the known ones. */
export function hostCauseWords(cause: string | undefined): string | undefined {
  if (!cause) return undefined;
  return HOST_CAUSES.find(([pattern]) => pattern.test(cause))?.[1] ?? cause;
}

export function baseURLHost(baseURL: string): string {
  try { return new URL(baseURL).host; } catch { return baseURL; }
}
export function dollars(value: number | undefined): string | undefined {
  return value === undefined ? undefined : `$${value.toFixed(value !== 0 && Math.abs(value) < 0.01 ? 4 : 2)}`;
}
