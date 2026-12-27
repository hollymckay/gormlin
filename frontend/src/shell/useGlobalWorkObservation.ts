import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { subscribePushedRead } from '../bridge/stateTopic';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import { transportDropCause } from '../bridge/transportDropCause';
import { createPersistentFailureProbe } from '../diagnostic/persistentFailure';
import type { HostClient, HostReady } from '../bridge/client';
import { withLiveOperations, type ConversationController } from './conversationControllerState';
import type { ActiveWorkItem } from '../bridge/generated/globalWork.gen';
import { sameGlobalWorkCounts } from './globalWorkCountsProjection';

/** The host's list of running turns, asked for again when a turn is admitted: the pushed read can be up to a second
 * behind. `asked` holds the turns admitted since, until the host has answered. */
export interface TurnQuestions { readonly asked: ReadonlySet<string>; readonly ask: (operationID: string) => void }

/** Joins the host's qualified current-work snapshot to retained controllers.
 * A failed read keeps the last snapshot on screen and is reported once per
 * failure run; it is read again after a second, or at the next push. Durable dispatch rows do not
 * promote themselves back into active work. */
export function useGlobalWorkObservation(client: HostClient, ready: HostReady | null,
  controllers: Readonly<Record<string, ConversationController>>,
  write: (update: (items: Record<string, ConversationController>) => Record<string, ConversationController>) => void) {
  const [counts, setCounts] = useState<HostReady['global_work_counts']>();
  const countsRef = useRef(counts); countsRef.current = counts;
  const observeCounts = useCallback((value: HostReady['global_work_counts'] | undefined) => {
    if (sameGlobalWorkCounts(countsRef.current, value)) return;
    countsRef.current = value;
    setCounts(value);
  }, []);
  const asked = useRef(new Set<string>()); const reader = useRef<() => Promise<void>>();
  const [, answered] = useState(0);
  const ask = useCallback((operationID: string) => {
    if (reader.current === undefined) return;
    asked.current.add(operationID);
    void reader.current().finally(() => { asked.current.delete(operationID); answered((count) => count + 1); });
  }, []);
  const turns = useMemo<TurnQuestions>(() => ({ asked: asked.current, ask }), [ask]);
  const apply = useCallback((value: HostReady['global_work_counts'] | undefined) => {
    const observations = (value?.operations ?? []) as readonly ActiveWorkItem[];
    write((items) => {
      let changed = false;
      const next = Object.fromEntries(Object.entries(items).map(([id, item]) => {
        const live = withLiveOperations(item, observations, value?.as_of, value?.scope, value?.completeness);
        changed ||= live !== item; return [id, live];
      }));
      return changed ? next : items;
    });
  }, [write]);
  useEffect(() => {
    if (ready === null) { observeCounts(undefined); apply(undefined); return undefined; }
    // A reader the host could not consult leaves its work out of the count;
    // the work that was observed is still counted and shown.
    observeCounts(ready.global_work_counts); apply(ready.global_work_counts);
    // The last snapshot is kept on a failure; one record follows the same cause persisting.
    const failure = createPersistentFailureProbe({ event: 'global_work.read.failed', surface: 'shell',
      report: reportActiveUIEvent, fields: { effect: 'last snapshot kept', recovery: 'read again after 1 s' } });
    let disposed = false, again = false;
    let pending: Promise<void> | null = null;
    let retry: ReturnType<typeof setTimeout> | undefined;
    // Pushes share one reader. Demand arriving during a read
    // gets one trailing fresh snapshot; attaching to the older read is not enough.
    // Retired-session responses cannot restore authority in the new session.
    const read = (): Promise<void> => {
      if (pending !== null) { again = true; return pending; }
      pending = (async () => {
        do {
          again = false; clearTimeout(retry);
          try {
            const value = await client.globalWorkCounts();
            if (disposed) return;
            if (value.scope !== 'host-active-work' || value.completeness !== 'active-only'
              || !Number.isFinite(Date.parse(value.as_of))) throw new Error('Unqualified global-work snapshot');
            observeCounts(value); apply(value);
            if (failure.ok()) reportActiveUIEvent({ level: 'info', event: 'global_work.read.recovered', surface: 'shell' });
          } catch (cause) {
            if (disposed) return;
            // The last snapshot stays on screen; nothing is drawn for the failure. A dropped socket
            // is recorded once by the reconnect (bridge.transport.closed) and this read repeats
            // there; anything else is this read's, once the same cause persists.
            if (transportDropCause(cause) !== null) continue;
            failure.fail(bridgeFailureText(cause));
            // A quiet turn may push nothing until it ends. While disconnected there is no ready host to ask.
            retry = setTimeout(() => { if (client.lastReady() !== null) void read(); }, 1000);
          }
        } while (again && !disposed);
      })().finally(() => { pending = null; });
      return pending;
    };
    const stop = subscribePushedRead(client, 'global_work', read, { minGapMs: 1000 });
    reader.current = read;
    return () => { disposed = true; clearTimeout(retry); reader.current = undefined; stop(); };
  }, [apply, client, observeCounts, ready]);
  useEffect(() => {
    if (ready !== null) apply(counts);
  }, [apply, controllers, counts, ready]);
  return { counts, turns };
}
