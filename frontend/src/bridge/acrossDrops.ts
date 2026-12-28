import type { ClientRequest } from './clientRequests';
import type { ReconnectController } from './reconnectController';
import { transportDropCause } from './transportDropCause';

/**
 * What a person asked for goes on over a dropped connection: it is sent again on the next one, so they wait instead of
 * being told about a connection that is back (RemoteConnectionStatus says it while it is down). There is one send per
 * connection, and what the host itself answers, a refusal too, ends it. When the page cannot connect again by itself,
 * an action ends with the cause; what the page shows by itself waits for the person's Retry.
 */
type PageConnection = Pick<ReconnectController, 'snapshot' | 'subscribe'>;
let connection: PageConnection | undefined;
export function installPageConnection(next: PageConnection): void { connection = next; }

/** The app was restarted, and with it ended what it was asked to do: only the person can ask for it again. */
export class HostRestarted extends Error {
  readonly cause_type = 'host_restarted';
  constructor(button: string) { super(`Gormlin was restarted before it answered. Press ${button} again.`); this.name = 'HostRestarted'; }
}
/** The person cancelled, asked anew or left while the connection was down. */
export class NoLongerWanted extends Error {
  readonly code = 'ERR-CANCELLED';
  constructor() { super('Cancelled while the connection to Gormlin was down.'); this.name = 'NoLongerWanted'; }
}

/** Resolves on the next connection after the drop that cause tells of; throws cause when it is not a drop. standing
 * waits also while the page cannot connect by itself. */
function nextConnection(cause: unknown, signal?: AbortSignal, standing = false): Promise<void> {
  const page = connection;
  if (transportDropCause(cause) === null || !page) return Promise.reject(cause);
  return new Promise((resolve, reject) => {
    const settle = (end: () => void) => { stop(); signal?.removeEventListener('abort', look); end(); };
    const look = () => {
      const now = page.snapshot();
      if (signal?.aborted) settle(() => reject(new NoLongerWanted()));
      else if (now.phase === 'ready') settle(resolve);
      else if (now.action !== 'none' && !standing) settle(() => reject({ ...cause as object, message: `The connection to Gormlin ended and does not come back by itself (${now.cause}).` }));
    };
    const stop = page.subscribe(look);
    signal?.addEventListener('abort', look);
    look();
  });
}

/** For a read that belongs to an action, and for the save of a setting: asked again of whichever app answers next. */
export async function acrossDrops<T>(send: () => Promise<T>): Promise<T> {
  for (;;) {
    try { return await send(); }
    catch (cause) { await nextConnection(cause); }
  }
}

/** For what the page shows by itself, and for a cancel, which is delivered whenever the page is connected again. */
export async function acrossEveryDrop<T>(send: () => Promise<T>): Promise<T> {
  for (;;) {
    try { return await send(); }
    catch (cause) { await nextConnection(cause, undefined, true); }
  }
}

/**
 * For a command, which the host runs once by its command id (internal/bridge/command_once.go): send must carry the same
 * id each time. It is sent again only to the app that ran when the person pressed button, and only until signal aborts.
 */
export async function commandAcrossDrops<T>(button: string, send: () => Promise<T>, signal?: AbortSignal): Promise<T> {
  let host = connection?.snapshot().hostIncarnation;
  for (;;) {
    if (signal?.aborted) throw new NoLongerWanted();
    try { return await send(); }
    catch (cause) { await nextConnection(cause, signal); }
    const next = connection?.snapshot().hostIncarnation;
    host ??= next;
    if (next !== host) throw new HostRestarted(button);
  }
}

/** How a page's requests go on over a drop. A command among them needs a command_id. */
export interface LastingRequests {
  /** A read, or the save of a setting. Saving the same value a second time changes nothing, so a restarted app gets it too. */
  readonly setting: ClientRequest;
  /** What would make a second copy, or do something a second time: after a restart only the person can ask for it again. */
  readonly once: ClientRequest;
}
export function requestsAcrossDrops(request: ClientRequest): LastingRequests {
  return { setting: (...args) => acrossDrops(() => request(...args)), once: (...args) => commandAcrossDrops('Save', () => request(...args)) };
}

/** The command had no answer: it may have been done all the same, so nobody may say that it was not. */
export const unanswered = (cause: unknown): boolean => transportDropCause(cause) !== null || cause instanceof HostRestarted;
