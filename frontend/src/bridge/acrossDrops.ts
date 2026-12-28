import type { HostClient } from './client';
import { transportDropCause } from './transportDropCause';

/**
 * Sends a request, and sends it again on the next connection when the connection dropped before its answer came. So the
 * person waits instead of being told about a connection that is back; RemoteConnectionStatus says it while it is down.
 *
 * Only for what the host may be asked twice: a read, a setting saved as a value, or a command the host runs once by its
 * command id (internal/providerhost/command_calls.go). There is one send per connection, and what the host itself
 * answers, a refusal too, ends it.
 */
export async function acrossDrops<T>(client: Pick<HostClient, 'subscribeHostReady'>, send: () => Promise<T>): Promise<T> {
  for (;;) {
    try { return await send(); }
    catch (cause) { if (transportDropCause(cause) === null) throw cause; }
    await new Promise<void>((resolve) => { const stop = client.subscribeHostReady(() => { stop(); resolve(); }); });
  }
}
