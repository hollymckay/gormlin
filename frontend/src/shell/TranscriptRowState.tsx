import { createContext, useCallback, useContext, useEffect, useRef, useSyncExternalStore, type ReactNode } from 'react';
import { createRowStateStore, type RowStateListener, type RowStateStore } from './transcriptRowStore';

const EMPTY_STORE = createRowStateStore();
const TranscriptRowStateContext = createContext<RowStateStore>(EMPTY_STORE);

/** Row-state paths are built only here: every id is escaped so one containing '/' cannot alias another path. */
const escapeID = (id: string): string => id.replace(/%/g, '%25').replace(/\//g, '%2F');
export const rowStatePath = (id: string): string => escapeID(id);
export const rowStateChild = (parent: string, id: string): string => `${parent}/${escapeID(id)}`;

/** State belongs to this mounted conversation transcript, not a virtual row instance. */
export function TranscriptRowStateProvider({ children }: { readonly children: ReactNode }) {
  const storeRef = useRef<RowStateStore | null>(null);
  if (storeRef.current === null) storeRef.current = createRowStateStore();
  const store = storeRef.current;
  useEffect(() => () => store.dispose(), [store]);
  return <TranscriptRowStateContext.Provider value={store}>{children}</TranscriptRowStateContext.Provider>;
}

const slotOf = (rowKey: string, field: string): string => `${rowKey}\u0000${field}`;

/** Release for what a cached value holds (an object URL, an abort). It runs when the entry is replaced by a
 *  different identity, evicted, or the transcript is disposed. */
export function useTranscriptRowCleanup(rowKey: string, field: string, identity = ''): (cleanup: () => void, bytes: number) => void {
  const store = useContext(TranscriptRowStateContext);
  const slot = slotOf(rowKey, field);
  return useCallback((cleanup: () => void, bytes: number) => store.trackCleanup(slot, identity, cleanup, bytes), [store, slot, identity]);
}

/** identity '' keeps a user choice by row. A cached result passes the identity of what it was computed
 *  for; under any other identity the value reads as `initial` and the old entry is released. */
export function useTranscriptRowValue<T>(rowKey: string, field: string, initial: T, identity = ''): readonly [T, (next: T | ((current: T) => T)) => void] {
  const store = useContext(TranscriptRowStateContext);
  const slot = slotOf(rowKey, field);
  store.observe(slot, identity);
  const subscribe = useCallback((listener: RowStateListener) => store.subscribe(slot, listener), [store, slot]);
  const getSnapshot = useCallback(() => store.get(slot, identity, initial), [store, slot, identity, initial]);
  const value = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  const setValue = useCallback((next: T | ((current: T) => T)) => {
    const current = store.get(slot, identity, initial);
    const value = typeof next === 'function' ? (next as (current: T) => T)(current) : next;
    if (!Object.is(value, current)) store.set(slot, identity, value);
  }, [store, slot, identity, initial]);
  return [value, setValue];
}
