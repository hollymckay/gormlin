import type { PalaceIndexEstimate } from '../bridge/generated/palace.gen';

/** Whole seconds as the largest two units: "45 s", "12 min", "3 h 05 min". */
export function durationText(seconds: number): string {
  const s = Math.max(0, Math.ceil(seconds));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.ceil(s / 60)} min`;
  const h = Math.floor(s / 3600);
  const m = Math.ceil((s - h * 3600) / 60);
  return m === 60 ? `${h + 1} h 00 min` : `${h} h ${String(m).padStart(2, '0')} min`;
}

/** A decimal amount: cents from one dollar up, four places from one cent, else two significant digits, so a small run is never shown as $0.00. */
export function amountText(amount: string, currency: string | null): string {
  const value = Number(amount);
  const shown = !Number.isFinite(value) ? amount : value >= 1 ? value.toFixed(2) : value >= 0.01 ? value.toFixed(4) : value > 0 ? String(Number(value.toPrecision(2))) : '0.00';
  return currency === null || currency === 'USD' ? `$${shown}` : `${shown} ${currency}`;
}

export function estimateCostText(e: PalaceIndexEstimate): string {
  if (!e.hosted) return 'No charge: the embedder runs on this computer.';
  if (e.cost === null) return `No price is available for ${e.model} (${e.cost_cause || 'no cause reported'}).`;
  return `About ${amountText(e.cost, e.currency)} for about ${e.estimated_tokens.toLocaleString('en-US')} tokens.`;
}

export function estimateTimeText(e: PalaceIndexEstimate): string {
  if (e.records === 0) return 'Nothing to embed.';
  if (e.time_basis === 'prior_run') return `About ${durationText(e.estimated_seconds)}, at the rate of the last completed run of this model in this database (${e.time_samples.toLocaleString('en-US')} records).`;
  if (e.time_basis === 'request_rate') return `About ${durationText(e.estimated_seconds)} of embedding requests, at the median rate of ${e.time_samples} recent requests. Saving time is not included.`;
  return 'No measured rate yet. The run shows its own rate once it starts.';
}

/** The basis line: how the token count was reached. */
export function estimateTokenBasisText(e: PalaceIndexEstimate): string {
  return `${e.records.toLocaleString('en-US')} records, ${e.input_bytes.toLocaleString('en-US')} bytes of subject and content, ÷ ${e.bytes_per_token} bytes per token = ${e.estimated_tokens.toLocaleString('en-US')} tokens (estimated; the usage ledger records the billed count).`;
}

/** Remaining time of a live run from its own rate: settled records over elapsed seconds since it was created. */
export function liveRemainingSeconds(run: { readonly created_at: string; readonly succeeded: number; readonly failed: number; readonly stale: number; readonly pending: number }, now: number): number | null {
  const started = Date.parse(run.created_at);
  const settled = run.succeeded + run.failed + run.stale;
  if (!Number.isFinite(started) || settled === 0 || now <= started) return null;
  return (run.pending * (now - started)) / settled / 1000;
}
