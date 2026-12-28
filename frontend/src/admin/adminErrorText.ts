import { transportDropCause } from '../bridge/transportDropCause';

/** Render typed bridge rejections without discarding their host cause. */
export function adminErrorText(cause: unknown, fallback: string): string {
  const drop = transportDropCause(cause); // the page's own word for it, not a code of the host
  if (drop !== null) return drop;
  let code = '';
  let message = '';
  if (cause instanceof Error) message = cause.message;
  if (typeof cause === 'object' && cause !== null) {
    const row = cause as { readonly code?: unknown; readonly message?: unknown };
    if (typeof row.code === 'string') code = row.code;
    if (typeof row.message === 'string') message = row.message;
  }
  if (code && message && message !== code && !message.startsWith(`${code}:`)) return `${code}: ${message}`;
  return message || code || fallback;
}
