import { reportActiveUIEvent } from '../diagnostic/uiEvent';

export type RowStateListener = () => void;

/** One slot is one (row path, state name). A slot holds ONE value for ONE identity.
 *  Identity '' is a user choice that belongs to the row (expanded, audit open).
 *  Any other identity names the thing a cached value was computed for (result or artifact
 *  digest, history item + tool call, image URI + declared metadata). */
export interface RowStateStore {
  get<T>(slot: string, identity: string, initial: T): T;
  /** A mounted consumer states which identity it now shows, even for a slot that holds nothing yet; writers of any other identity are then stale. */
  observe(slot: string, identity: string): void;
  set<T>(slot: string, identity: string, value: T): void;
  subscribe(slot: string, listener: RowStateListener): () => void;
  /** Registers the release for what the slot's current identity holds (an object URL, an abort), and how many bytes that is. */
  trackCleanup(slot: string, identity: string, cleanup: () => void, bytes: number): void;
  dispose(): void;
  size(): number;
}

interface Entry { identity: string; latest: string; hasValue: boolean; value: unknown; cleanup?: () => void; bytes: number }

export const MAX_CACHED_ROW_VALUES = 50_000;
/** Pictures of rows that are not drawn are kept up to this size together, and read again when their row comes back. */
export const MAX_HELD_BYTES = 16 * 1024 * 1024;

function runCleanup(slot: string, cleanup: (() => void) | undefined, cause: string): void {
  if (cleanup === undefined) return;
  try { cleanup(); } catch (error) {
    reportActiveUIEvent({ level: 'warn', event: 'chat.row_state.cleanup_failed', surface: 'chat',
      cause: error instanceof Error ? error.message : 'cleanup_threw', fields: { slot, reason: cause } });
  }
}

/** Eviction order: least recently written or mounted first (every set, trackCleanup and subscribe moves
 *  a slot to the back). A slot a mounted row subscribes to is never evicted, so a row on screen never
 *  loses its value or has its object URL revoked under it. Eviction and replacement both run the
 *  entry's cleanup, so a dropped image entry revokes its object URL at once. */
export function createRowStateStore(maxEntries = MAX_CACHED_ROW_VALUES): RowStateStore {
  const entries = new Map<string, Entry>();
  const listeners = new Map<string, Set<RowStateListener>>();
  let held = 0;
  const touch = (slot: string, entry: Entry) => { entries.delete(slot); entries.set(slot, entry); };
  const evict = () => {
    while (entries.size > maxEntries || held > MAX_HELD_BYTES) {
      let victim: string | undefined;
      for (const [slot, entry] of entries) { if (!listeners.has(slot) && (entries.size > maxEntries || entry.bytes > 0)) { victim = slot; break; } }
      if (victim === undefined) return;
      const entry = entries.get(victim);
      held -= entry?.bytes ?? 0;
      entries.delete(victim);
      runCleanup(victim, entry?.cleanup, 'evicted');
    }
  };
  /** The entry a writer for `identity` may change; null when a newer identity is already on screen. */
  const claim = (slot: string, identity: string): Entry | null => {
    const entry = entries.get(slot);
    if (entry === undefined) return { identity, latest: identity, hasValue: false, value: undefined, bytes: 0 };
    if (entry.latest !== identity) return null;
    if (entry.identity === identity) return entry;
    runCleanup(slot, entry.cleanup, 'identity_replaced');
    held -= entry.bytes;
    return { identity, latest: identity, hasValue: false, value: undefined, bytes: 0 };
  };
  return {
    get<T>(slot: string, identity: string, initial: T): T {
      const entry = entries.get(slot);
      return entry !== undefined && entry.identity === identity && entry.hasValue ? entry.value as T : initial;
    },
    observe(slot, identity) {
      const entry = entries.get(slot);
      if (entry !== undefined) { entry.latest = identity; return; }
      // An empty slot still remembers what is on screen, so a reply for any other identity cannot claim it.
      entries.set(slot, { identity, latest: identity, hasValue: false, value: undefined, bytes: 0 });
      evict();
    },
    set(slot, identity, value) {
      const entry = claim(slot, identity);
      if (entry === null) return;
      if (entry.hasValue && Object.is(entry.value, value)) return;
      entry.value = value; entry.hasValue = true;
      touch(slot, entry); evict();
      listeners.get(slot)?.forEach((listener) => listener());
    },
    subscribe(slot, listener) {
      const set = listeners.get(slot) ?? new Set<RowStateListener>();
      set.add(listener); listeners.set(slot, set);
      const entry = entries.get(slot); if (entry !== undefined) touch(slot, entry);
      return () => {
        set.delete(listener);
        if (set.size > 0 || listeners.get(slot) !== set) return;
        listeners.delete(slot);
        // A row that is gone and left nothing in its slot leaves no slot either: a long chat had fifty thousand empty ones.
        const left = entries.get(slot);
        if (left !== undefined && !left.hasValue && left.cleanup === undefined) entries.delete(slot);
      };
    },
    trackCleanup(slot, identity, cleanup, bytes) {
      const entry = claim(slot, identity);
      if (entry === null) { runCleanup(slot, cleanup, 'stale_identity'); return; }
      if (entry === entries.get(slot)) runCleanup(slot, entry.cleanup, 'cleanup_replaced');
      held += bytes - entry.bytes;
      entry.cleanup = cleanup; entry.bytes = bytes;
      touch(slot, entry); evict();
    },
    dispose() {
      for (const [slot, entry] of entries) runCleanup(slot, entry.cleanup, 'disposed');
      entries.clear(); listeners.clear(); held = 0;
    },
    size: () => entries.size,
  };
}
