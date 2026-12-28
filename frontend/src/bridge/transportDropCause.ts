/**
 * The cause text of a read rejected because its socket dropped or was down, or
 * null for every other rejection.
 *
 * Every pending request is rejected with code 'disconnected' when the transport
 * closes (pendingRequests.disconnect, client.ts ready-waiters), and so is one
 * made while it is not open. The reconnect
 * controller records that drop once, as bridge.transport.closed, and the read
 * repeats by itself on the new connection. A read must therefore not restate a
 * drop as its own problem: nothing an operator can do would follow. A host
 * refusal (ERR-*), a malformed reply, a missing host, a superseded read or a
 * local defect is NOT a drop and stays reportable by its own route.
 */
export function transportDropCause(reason: unknown): string | null {
  if (typeof reason !== 'object' || reason === null) return null;
  const row = reason as { readonly code?: unknown; readonly message?: unknown };
  if (row.code !== 'disconnected') return null;
  return typeof row.message === 'string' && row.message !== '' ? row.message : 'The host connection dropped.';
}

/** The host answered, and its answer is no: every code of its own begins with ERR-. */
export function hostRefused(reason: unknown): boolean {
  const code = typeof reason === 'object' && reason !== null ? (reason as { readonly code?: unknown }).code : undefined;
  return typeof code === 'string' && code.startsWith('ERR-');
}
