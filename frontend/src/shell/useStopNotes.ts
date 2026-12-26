import { useCallback, useEffect, useRef, useState, type MutableRefObject } from 'react';
import type { CancelOutcome } from '../bridge/generated/common.gen';
import { hasActiveConversationWork, type ConversationController } from './conversationControllerState';
import { typedErrorOf } from './transcriptModel';

/** What the last Stop press is doing, in one line under the message box. `pressedAt` changes with every press. */
export interface StopNote { readonly text: string; readonly pressedAt: number; readonly state: 'stopping' | 'ended' | 'failed' }
interface Entry extends StopNote { readonly accepted: boolean; readonly operations: readonly string[] }
type Announce = (level: 'polite' | 'assertive', message: string) => void;
type Controllers = Readonly<Record<string, ConversationController>>;
const ENDED_NOTE_MS = 5_000;
const keyOf = (operation: ConversationController['operations'][number]) => operation.operationId ?? operation.requestId;

/** Answers a Stop press on screen and to a screen reader: at once, and again when the turn ends, when nothing was
 * running, or when the stop failed. A press is never held back by an earlier one. */
export function useStopNotes(current: MutableRefObject<Controllers>, activeID: MutableRefObject<string | null>,
  busy: (item: ConversationController | undefined) => boolean,
  send: (id: string, intent: 'stop', cause: string) => Promise<CancelOutcome>, announce?: Announce) {
  const busyNow = useRef(busy); busyNow.current = busy;
  const notes = useRef<Record<string, Entry | undefined>>({});
  const [, rerender] = useState(0);
  const put = useCallback((id: string, entry: Entry | undefined) => { notes.current = { ...notes.current, [id]: entry }; rerender((revision) => revision + 1); }, []);
  const end = useCallback((id: string, entry: Entry, text: string) => {
    const ended: Entry = { ...entry, text, state: 'ended' };
    put(id, ended); announce?.('polite', text);
    setTimeout(() => { if (notes.current[id] === ended) put(id, undefined); }, ENDED_NOTE_MS);
  }, [announce, put]);
  const stop = useCallback(async (target?: string, cause = 'stop_control'): Promise<void> => {
    const id = target ?? activeID.current; if (!id) return;
    if (cause === 'escape' && !busyNow.current(current.current[id])) { await send(id, 'stop', cause); return; } // Esc in an idle chat says nothing.
    const earlier = notes.current[id]; const pressedAt = performance.now();
    put(id, { ...(earlier?.state === 'stopping' ? earlier : { accepted: false, operations: (current.current[id]?.operations ?? []).map(keyOf) }),
      text: 'Stopping.', state: 'stopping', pressedAt });
    announce?.('polite', 'Stopping.');
    // Only the newest press may say it reached nothing or failed; once any press was accepted, the turn's end is the answer.
    const newest = () => { const entry = notes.current[id]; return entry?.pressedAt === pressedAt && !entry.accepted ? entry : undefined; };
    try {
      const outcome = await send(id, 'stop', cause);
      const entry = notes.current[id];
      if (outcome === 'not_found' || outcome === 'completed_before_cancel') { const mine = newest(); if (mine) end(id, mine, 'Nothing was running.'); }
      else if (entry?.state === 'stopping') put(id, { ...entry, accepted: true });
    } catch (error) {
      const mine = newest(); if (!mine) return;
      const text = typedErrorOf(error)?.message || 'Stop failed. Press Stop again.';
      put(id, { ...mine, text, state: 'failed' }); announce?.('assertive', text);
    }
  }, [activeID, announce, current, end, put, send]);
  useEffect(() => {
    for (const [id, entry] of Object.entries(notes.current)) {
      const item = current.current[id];
      if (entry?.state === 'failed' && !busy(item)) put(id, undefined);
      // The stopped turn is what ends, not the chat: a queued message may already have started the next turn.
      if (entry?.state === 'stopping' && entry.accepted && !(item && hasActiveConversationWork({ ...item,
        operations: item.operations.filter((operation) => entry.operations.includes(keyOf(operation))) }))) end(id, entry, 'Stopped.');
    }
  });
  return { stop, notes: notes.current as Readonly<Record<string, StopNote | undefined>> };
}
