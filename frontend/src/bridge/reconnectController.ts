import type { HostClient } from './client';

export type ReconnectFailureKind = 'transient' | 'auth' | 'protocol' | 'oversize' | 'unknown';
// Fields are declared and assigned rather than written as constructor parameter
// properties: tests load this file through Node's strip-only TypeScript mode,
// which refuses parameter properties (ERR_UNSUPPORTED_TYPESCRIPT_SYNTAX).
/** cause is safe diagnostic text only; original is opaque evidence, never render/log it. */
export class ReconnectFailure extends Error {
  readonly kind: ReconnectFailureKind;
  readonly original?: unknown;
  constructor(kind: ReconnectFailureKind, cause: string, original?: unknown) {
    super(cause);
    this.kind = kind;
    this.original = original;
    this.name = 'ReconnectFailure';
    Object.freeze(this);
  }
}
/** What a person reads about a connection that does not come back by itself; the failure's own words are for the log. */
export function connectionEndedText(failure: ReconnectFailure | undefined): string {
  const why = failure?.kind === 'protocol' ? ': this page and the app did not understand each other'
    : failure?.kind === 'oversize' ? ': this page sent more at once than the app takes' : '';
  return `The connection to Gormlin ended${why}. It does not come back by itself.`;
}
export type ReconnectSnapshot = Readonly<{
  epoch: number;
  phase: 'connecting' | 'offline' | 'reconnecting' | 'ready';
  action: 'none' | 'retry' | 'sign-in';
  cause?: string;
  failure?: ReconnectFailure;
  retryInMs?: number;
  /** The app this page is connected to, or was last. */
  hostIncarnation?: string;
}>;
export type ReconnectAttempt = Readonly<{
  epoch: number;
  signal: AbortSignal;
  isCurrent(): boolean;
}>;
export type RecoveryContext = ReconnectAttempt & Readonly<{
  hostIncarnation: string;
  previousHostIncarnation: string | undefined;
  /** true on initial/unknown baseline too: no process cursor may be trusted then. */
  resetProcessCursors: boolean;
}>;
export type ReconnectStatus = Readonly<{
  epoch: number;
  phase: 'connecting' | 'open' | 'closed';
  failure?: ReconnectFailure;
}>;
export interface ReconnectConnection {
  readonly epoch: number;
  /** Synchronous: install this channel on the ONE existing Transport/HostClient. */
  install(client: HostClient): void;
  status(): ReconnectStatus;
  /** Must replay current status synchronously, including an already closed channel. */
  subscribeStatus(listener: (status: ReconnectStatus) => void): () => void;
  /** Exact installed attempt's HostReady, NOT socket open or a stale client cache. */
  ready(client: HostClient): Promise<Readonly<{ epoch: number; hostIncarnation: string }>>;
  /** Idempotent, synchronous, releases only this connection; never shared client/work. */
  close(): void;
}
export interface ReconnectOptions {
  connect(attempt: ReconnectAttempt): Promise<ReconnectConnection>;
  client: HostClient;
  refreshViews(epoch: number, context: RecoveryContext): Promise<void>;
  /** Called once when closed attempts persist for 3 closes or 30 seconds. */
  onTransportOutage?(cause: string, closedAttempts: number, outageSeconds: number): void;
  /** Monotonic milliseconds (default performance.now()), never the wall clock: an NTP step or sleep resume must not fake an outage. Injectable for tests. */
  now?(): number;
  setOutageTimer?(callback: () => void, delayMs: number): ReturnType<typeof setTimeout>;
  clearOutageTimer?(timer: ReturnType<typeof setTimeout>): void;
  setRetryTimer?(callback: () => void, delayMs: number): ReturnType<typeof setTimeout>;
  clearRetryTimer?(timer: ReturnType<typeof setTimeout>): void;
}
export interface ReconnectController {
  start(): void;
  stop(): void;
  snapshot(): ReconnectSnapshot;
  subscribe(listener: () => void): () => void;
}

/**
 * B12 adapter contract: connect prepares but MUST NOT install a channel. Installation
 * runs here only after the epoch check. Abort must release partial resources; a late
 * result is closed here. install/close/unsubscribe must not throw or defer effects.
 * Use this epoch for SocketHostChannel and begin above any bootstrap channel epoch
 * (bootstrap channel should use 0). Keep this controller and client for page lifetime.
 * ready must capture HostReady from this exact installed channel, with a bounded
 * timeout, and reject on loss; hostIncarnation comes ONLY from host_incarnation.
 *
 * Current ChannelStatus has only prose cause, no typed close code. B12 needs socket
 * classification work upstream: preserve typed protocol/size and authoritative auth
 * evidence. Never parse cause prose or infer auth from browser error events. Without
 * classification use unknown (deliberate retry); only proven transient failures loop.
 * Adapter/recovery errors should be ReconnectFailure with safe cause and original
 * evidence. Untyped throws remain available as opaque original, never logged.
 *
 * View refresh restores attachments, retains drafts and resets cursors when requested.
 * It fences its async effects with context.isCurrent()/signal after every await.
 * stop/start is deliberate retry after sign-in/protocol/unknown failures.
 * stop removes connection subscriptions; UI subscriptions persist until their
 * returned disposer is called (so stop/start remains observable).
 */
export function createReconnectController(options: ReconnectOptions): ReconnectController {
  let epoch = 0;
  let running = false;
  let failures = 0;
  let outageStartedAt: number | undefined;
  let closedAttempts = 0;
  let latestCloseCause = '';
  let outageWarnTimer: ReturnType<typeof setTimeout> | undefined;
  let outageWarned = false;
  const now = options.now ?? ((): number => performance.now());
  const setOutageTimer = options.setOutageTimer ?? setTimeout;
  const clearOutageTimer = options.clearOutageTimer ?? clearTimeout;
  const setRetryTimer = options.setRetryTimer ?? setTimeout;
  const clearRetryTimer = options.clearRetryTimer ?? clearTimeout;
  const clearOutage = (): void => {
    if (outageWarnTimer !== undefined) clearOutageTimer(outageWarnTimer);
    outageWarnTimer = undefined;
    outageStartedAt = undefined;
    closedAttempts = 0;
    latestCloseCause = '';
    outageWarned = false;
  };
  const warnForOutage = (): void => {
    if (outageWarned || outageStartedAt === undefined) return;
    outageWarned = true;
    if (outageWarnTimer !== undefined) clearOutageTimer(outageWarnTimer);
    outageWarnTimer = undefined;
    const duration = Math.max(0, (now() - outageStartedAt) / 1000);
    try { options.onTransportOutage?.(latestCloseCause, closedAttempts, duration); }
    catch { console.warn('bridge.reconnect', { epoch, cause: 'transport outage observer threw' }); }
  };
  const recordClosedAttempt = (failure: ReconnectFailure): void => {
    latestCloseCause = failure.message;
    if (outageStartedAt === undefined) {
      outageStartedAt = now();
      outageWarnTimer = setOutageTimer(() => {
        outageWarnTimer = undefined;
        warnForOutage();
      }, 30_000);
    }
    closedAttempts += 1;
    if (closedAttempts >= 3) warnForOutage();
  };
  let incarnation: string | undefined; // whose views were read last
  let connectedTo: string | undefined;
  let state: ReconnectSnapshot = Object.freeze({ epoch, phase: 'offline', action: 'none' });
  let timer: ReturnType<typeof setTimeout> | undefined;
  let abort: AbortController | undefined;
  let owned: ReconnectConnection | undefined;
  let unsubscribe: (() => void) | undefined;
  const listeners = new Set<() => void>();
  const normalize = (error: unknown): ReconnectFailure => error instanceof ReconnectFailure
    ? error : new ReconnectFailure('unknown', 'Unclassified connection or recovery failure', error);
  const publish = (next: Omit<ReconnectSnapshot, 'hostIncarnation'>): void => {
    state = Object.freeze({ ...next, hostIncarnation: connectedTo });
    console.info('bridge.reconnect', { epoch: next.epoch, phase: next.phase,
      host_incarnation: connectedTo, cause: next.cause ?? next.phase });
    for (const listener of [...listeners]) {
      try { listener(); } catch {
        console.warn('bridge.reconnect', { epoch: next.epoch, cause: 'status observer threw' });
      }
    }
  };
  const release = (): void => {
    if (timer !== undefined) clearRetryTimer(timer);
    timer = undefined;
    const oldAbort = abort; abort = undefined;
    const oldUnsubscribe = unsubscribe; unsubscribe = undefined;
    const oldOwned = owned; owned = undefined;
    oldUnsubscribe?.();
    oldAbort?.abort();
    oldOwned?.close();
  };
  const fail = (attempt: ReconnectAttempt, error: unknown): number | undefined => {
    if (!attempt.isCurrent()) return undefined;
    const failure = normalize(error);
    // Invalidate before teardown: close/abort can synchronously call old callbacks.
    ++epoch;
    release();
    const retry = failure.kind === 'transient';
    const delay = retry
      ? Math.min(30_000, 500 * 2 ** Math.min(failures++, 6)) * (0.5 + Math.random() * 0.5)
      : undefined;
    const retryInMs = delay === undefined ? undefined : Math.max(500, Math.round(delay));
    const fencedEpoch = epoch;
    if (retryInMs !== undefined) {
      timer = setRetryTimer(() => {
        timer = undefined;
        if (running && epoch === fencedEpoch) void begin(true);
      }, retryInMs);
    }
    publish({
      epoch, phase: 'offline', action: failure.kind === 'auth' ? 'sign-in' : retry ? 'none' : 'retry',
      cause: failure.message, failure, retryInMs,
    });
    return fencedEpoch;
  };
  const begin = async (reconnecting: boolean): Promise<void> => {
    const attemptEpoch = ++epoch;
    abort = new AbortController();
    const signal = abort.signal;
    const attempt: ReconnectAttempt = Object.freeze({
      epoch: attemptEpoch, signal,
      isCurrent: () => running && epoch === attemptEpoch && !signal.aborted,
    });
    publish({ epoch, phase: reconnecting ? 'reconnecting' : 'connecting', action: 'none' });
    if (!attempt.isCurrent()) return;
    try {
      const connection = await options.connect(attempt);
      if (!attempt.isCurrent()) { connection.close(); return; }
      owned = connection;
      if (connection.epoch !== attemptEpoch) {
        throw new ReconnectFailure('protocol', 'Connect result epoch does not match attempt');
      }
      connection.install(options.client);
      if (!attempt.isCurrent()) return;
      const watch = (status: ReconnectStatus): void => {
        if (!attempt.isCurrent() || status.epoch !== attemptEpoch) return;
        if (status.phase === 'closed') {
          const failure = status.failure ?? new ReconnectFailure('unknown', 'Connection closed without typed evidence');
          const offlineEpoch = fail(attempt, failure);
          // Attempt fencing and the channel dropping its listeners make one closed status
          // per attempt. Count closes until exact-channel HostReady restores the route.
          if (offlineEpoch !== undefined && running && epoch === offlineEpoch) {
            recordClosedAttempt(failure);
          } else if (offlineEpoch !== undefined) {
            console.info('bridge.reconnect', { epoch: attemptEpoch, current_epoch: epoch, running,
              cause: 'closed attempt accounting skipped after controller state changed' });
          }
        }
      };
      const off = connection.subscribeStatus(watch);
      // A synchronous initial closed status can have retired this attempt.
      if (!attempt.isCurrent()) { off(); return; }
      unsubscribe = off;
      watch(connection.status());
      if (!attempt.isCurrent()) return;
      const ready = await connection.ready(options.client);
      if (!attempt.isCurrent()) return;
      if (ready.epoch !== attemptEpoch || !ready.hostIncarnation) {
        throw new ReconnectFailure('protocol', 'HostReady lacks exact epoch or host incarnation');
      }
      if (connection.status().phase !== 'open') {
        throw new ReconnectFailure('unknown', 'HostReady arrived without an open current connection');
      }
      const context: RecoveryContext = Object.freeze({
        ...attempt, hostIncarnation: ready.hostIncarnation,
        previousHostIncarnation: incarnation,
        resetProcessCursors: incarnation !== ready.hostIncarnation,
      });
      // The exact channel's HostReady makes the transport usable while required views refresh.
      // This ends the transport outage: the next closed attempt is a new one.
      if (outageStartedAt !== undefined && !outageWarned && now() - outageStartedAt >= 30_000) {
        warnForOutage();
      }
      clearOutage();
      failures = 0;
      connectedTo = ready.hostIncarnation;
      publish({ epoch, phase: 'ready', action: 'none' });
      void recover(attempt, context);
    } catch (error) { fail(attempt, error); }
  };
  // A failed required refresh follows the existing connection failure and retry path.
  const recover = async (attempt: ReconnectAttempt, context: RecoveryContext): Promise<void> => {
    const began = performance.now();
    try {
      await options.refreshViews(attempt.epoch, context);
    } catch (error) {
      if (!attempt.isCurrent()) return;
      console.warn('bridge.reconnect.recovery', { epoch: attempt.epoch, step: 'refreshViews', outcome: 'failed',
        cause: error instanceof Error ? error.message : String(error), elapsed_ms: Math.round(performance.now() - began) });
      fail(attempt, error);
      return;
    }
    if (!attempt.isCurrent()) return;
    // Commit the baseline once the views are read: a later reconnect resets process cursors against it.
    incarnation = context.hostIncarnation;
    console.info('bridge.reconnect.recovery', { epoch: attempt.epoch, step: 'refreshViews', outcome: 'done', elapsed_ms: Math.round(performance.now() - began) });
  };
  return {
    start(): void {
      if (running) return;
      running = true;
      failures = 0;
      void begin(false);
    },
    stop(): void {
      if (!running) return;
      running = false;
      ++epoch;
      clearOutage();
      release();
      publish({ epoch, phase: 'offline', action: 'none' });
    },
    snapshot: () => state,
    subscribe(listener): () => void {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
