import { useCallback, useEffect, useState, type MutableRefObject } from 'react';
import { STOP_UNCONFIRMED } from '../bridge/conversationInboxClient';
import type { ConversationStopReply } from '../bridge/generated/conversationInbox.gen';
import { operationState, runningOperation, type ConversationController } from './conversationControllerState';
import { typedErrorOf } from './transcriptModel';

/** The newest Stop press, in one line under the message box. `operation` is the turn it is for. */
export interface StopNote { readonly text: string; readonly pressedAt: number; readonly state: 'stopping' | 'unconfirmed' | 'ended' | 'failed'; readonly operation?: string }
type Controllers = Readonly<Record<string, ConversationController>>;
const UNCONFIRMED_AFTER_MS = 10_000;
const NOTE_MS = { ended: 5_000, failed: 10_000 };
const following = (note: StopNote | undefined) => note?.state === 'stopping' || note?.state === 'unconfirmed';

/** Answers a Stop press at once, and again when its turn ends, when nothing was running, or when the stop failed. */
export function useStopNotes(current: MutableRefObject<Controllers>, activeID: MutableRefObject<string | null>,
  busy: (item: ConversationController | undefined) => boolean, send: (id: string, intent: 'stop', cause: string) => Promise<ConversationStopReply>) {
  const [notes, setNotes] = useState<Readonly<Record<string, StopNote | undefined>>>({});
  // The line belongs to the newest press, and its first ending stands: any other answer changes nothing.
  const update = useCallback((id: string, pressedAt: number, change: Partial<StopNote>) => {
    setNotes((all) => { const note = all[id]; return note?.pressedAt === pressedAt && following(note) ? { ...all, [id]: { ...note, ...change } } : all; });
    if (change.state === 'ended' || change.state === 'failed') setTimeout(() => setNotes((all) => all[id]?.pressedAt === pressedAt ? { ...all, [id]: undefined } : all), NOTE_MS[change.state]);
  }, []);
  const stop = async (target?: string, cause = 'stop_control'): Promise<void> => {
    const id = target ?? activeID.current; if (!id) return;
    if (cause === 'escape' && !busy(current.current[id])) { await send(id, 'stop', cause); return; } // Esc in an idle chat says nothing.
    const pressedAt = performance.now(); const operation = runningOperation(current.current[id])?.operationId ?? undefined;
    setNotes((all) => ({ ...all, [id]: { text: 'Stopping.', state: 'stopping', pressedAt, operation } }));
    setTimeout(() => update(id, pressedAt, { text: STOP_UNCONFIRMED, state: 'unconfirmed' }), UNCONFIRMED_AFTER_MS);
    try {
      const reply = await send(id, 'stop', cause);
      update(id, pressedAt, reply.operation_id ? { operation: reply.operation_id }
        : { text: operation ? 'That turn had already ended.' : 'Nothing was running.', state: 'ended' });
    } catch (error) {
      const failure = typedErrorOf(error);
      update(id, pressedAt, { text: failure?.message || 'Stop failed. Press Stop again.', state: failure?.code === 'control-not-reached' ? 'unconfirmed' : 'failed' });
    }
  };
  useEffect(() => {
    for (const [id, note] of Object.entries(notes)) {
      if (!note || !following(note)) continue;
      const item = current.current[id]; const state = operationState(item, note.operation);
      if (state && !['requested', 'pending', 'cancelling', 'held'].includes(state)) update(id, note.pressedAt, { text: state === 'completed' ? 'That turn had already ended.' : 'Stopped.', state: 'ended' });
      else if (note.state === 'unconfirmed' && !busy(item)) setNotes((all) => ({ ...all, [id]: undefined }));
    }
  });
  return { stop, notes };
}
