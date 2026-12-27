import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader, type PaneRecoveryScope } from '../shell/paneRecovery';
import type { HostClient } from '../bridge/client';
import type { HostDiagnosticsReply } from '../bridge/generated/hostDiagnostics.gen';
import { isBrowserView } from '../bridge/browserRuntime';

const SEEN_EVENT = 'gormlin:diagnostics-seen';
const seenKey = (session: string) => `gormlin.diag.seen.${session}`;

function failureCode(cause: unknown): string {
  if (typeof cause === 'object' && cause !== null && 'code' in cause
    && typeof cause.code === 'string' && /^[a-zA-Z0-9_-]{1,80}$/.test(cause.code)) return cause.code;
  return cause instanceof ReadInvalidated ? 'read-invalidated' : 'unclassified';
}

function storedSeen(session: string): number {
  try {
    const value = Number(localStorage.getItem(seenKey(session)) ?? 0);
    return Number.isSafeInteger(value) && value >= 0 ? value : 0;
  } catch { return 0; /* storage can be disabled */ }
}

export interface RecentProblemsRecoveryOptions {
  readonly visible?: boolean;
  readonly scope?: PaneRecoveryScope;
}

/**
 * Shared session-keyed acknowledgment cursor for Diagnostics, the Admin rail
 * and the host-problem chip. Every retained row needs the person, so the count
 * after the cursor is what the badge shows.
 * The ring sequence belongs to reply.session_id (diaghost.Service), not the
 * transport epoch. A reconnect must not erase the operator's seen history.
 */
export function useRecentProblems(client: HostClient, active: boolean,
  { visible = true, scope }: RecentProblemsRecoveryOptions = {}) {
  const [reply, setReply] = useState<HostDiagnosticsReply | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [unseen, setUnseen] = useState(0);
  const [stale, setStale] = useState(true);
  const seen = useRef<{ session: string; seq: number } | null>(null);
  const owner = useRef<PushedReadController | null>(null);
  // full: the open panel's next read is every section, the components
  // (credential sources, an Ollama probe) included. Only opening the panel or
  // a refresh sets it, never a ring push.
  const full = useRef(false);
  const shown = useRef(visible);
  shown.current = visible;

  useLayoutEffect(() => {
    const controller = createPushedReadController(client, 'diagnostics', async guard => {
      // A ring push (a new problem row) reads only the problem sections, which
      // every reply carries; the open panel keeps its other sections from its
      // last full read. Reading the components would observe the credential
      // sources again: a failed probe is a new problem row, whose push read and
      // probed again, every few seconds for as long as Ollama was down.
      const every = active && full.current;
      full.current = false;
      const sections = every ? {} : { sections: ['session'] as const };
      try {
        const previous = seen.current;
        const cursor = previous ? Math.max(previous.seq, storedSeen(previous.session)) : 0;
        let result = await client.hostDiagnostics({
          after_seq: 0, limit: active ? 200 : 0, count_errors_after_seq: cursor, ...sections,
        });
        guard.check();
        const changedSession = !previous || previous.session !== result.session_id;
        let nextSeen = { session: result.session_id,
          seq: changedSession ? storedSeen(result.session_id) : cursor };
        // Never count this session's errors against a previous session's sequence.
        // Recount even when the new session's stored cursor is zero.
        if (!active && changedSession && nextSeen.seq !== cursor) {
          result = await client.hostDiagnostics({
            after_seq: 0, limit: 0, count_errors_after_seq: nextSeen.seq, ...sections,
          });
          guard.check();
          if (result.session_id !== nextSeen.session) throw new ReadInvalidated();
        }
        guard.check();
        if (active) {
          const through = result.recent.newest_seq;
          const advanced = through > nextSeen.seq;
          nextSeen = { session: result.session_id, seq: through };
          seen.current = nextSeen;
          try { localStorage.setItem(seenKey(result.session_id), String(through)); } catch { /* storage can be disabled */ }
          if (advanced) window.dispatchEvent(new Event(SEEN_EVENT));
          setUnseen(previous => guard.isCurrent() ? 0 : previous);
        } else {
          seen.current = nextSeen;
          const count = result.recent.errors_after;
          setUnseen(previous => guard.isCurrent() ? count : previous);
        }
        const observed = result;
        setReply(previous => !guard.isCurrent() ? previous
          : every || !active || previous?.session_id !== observed.session_id ? observed : { ...previous, ...observed });
        setError(previous => guard.isCurrent() ? null : previous);
        setStale(previous => guard.isCurrent() ? false : previous);
        if (guard.recovery) console.info('host.pane.reader_recovered', {
          pane: 'admin', reader: 'admin.recent-problems', epoch: guard.epoch, selection: active ? 'diagnostics' : 'badge',
        });
      } catch (cause) {
        if (every) full.current = true; // the next read is the full one again
        console.warn('host.pane.reader_failed', {
          pane: 'admin', reader: 'admin.recent-problems', epoch: guard.epoch,
          selection: active ? 'diagnostics' : 'badge',
          cause: guard.isCurrent() ? 'diagnostics-read-failed' : 'superseded',
          failure_code: failureCode(cause),
        });
        if (guard.isCurrent()) {
          setError(previous => guard.isCurrent()
            ? (cause instanceof Error ? cause.message : 'Host diagnostics could not be read.') : previous);
          setStale(previous => guard.isCurrent() ? true : previous);
        }
        throw cause;
      }
    }, { isCurrent: () => shown.current, initialRead: false });
    owner.current = controller;
    const onSeen = () => {
      if (!active) void controller.refresh().catch(() => undefined);
    };
    window.addEventListener(SEEN_EVENT, onSeen);
    return () => {
      window.removeEventListener(SEEN_EVENT, onSeen);
      controller.dispose();
      if (owner.current === controller) owner.current = null;
    };
  }, [client, active]);

  useLayoutEffect(() => {
    setStale(true);
    if (!visible) { owner.current?.invalidate(); return; }
    full.current = true; // the panel opened or was shown again
    if (!isBrowserView() || client.lastReady()) void owner.current?.refresh().catch(() => undefined);
  }, [client, active, visible]);

  const refresh = useCallback(async (_epoch: number, context: RecoveryContext) => {
    const controller = owner.current;
    if (!controller) throw new ReadInvalidated();
    full.current = true;
    await controller.refresh(context);
  }, []);
  const invalidate = useCallback(() => {
    owner.current?.invalidate();
    setStale(true);
  }, []);
  usePaneRecoveryReader({ id: 'admin.recent-problems', refresh, invalidate, visible }, scope);
  return { reply, error, unseen, stale, refresh };
}
