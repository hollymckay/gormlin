import { useCallback, useEffect, useState, type MutableRefObject } from 'react';
import { STOP_UNCONFIRMED } from '../bridge/conversationInboxClient';
import type { ConversationStopReply } from '../bridge/generated/conversationInbox.gen';
import { operationState, type ConversationController } from './conversationControllerState';
import { typedErrorOf } from './transcriptModel';

/** The newest Stop press, in one line under the message box. `operation` is the turn it is for, `chat` the name of
 * its chat. */
export interface StopNote { readonly text: string; readonly pressedAt: number; readonly state: 'stopping' | 'unconfirmed' | 'ended' | 'failed'; readonly chat?: string; readonly operation?: string }
type Controllers = Readonly<Record<string, ConversationController>>;
const TIME_UP_MS = 10_000;
const NOTE_MS = { stopping: undefined, unconfirmed: 10_000, ended: 5_000, failed: 10_000 };
const END_TEXT: Readonly<Record<string, string | undefined>> = { cancelled: 'Stopped.', completed: 'That turn had already finished.', failed: 'That turn had already failed.' };
const following = (note: StopNote | undefined) => note?.state === 'stopping' || note?.state === 'unconfirmed';

/** Answers a Stop press at once, then follows its turn until that turn's end is known here or the time is up. */
export function useStopNotes(current: MutableRefObject<Controllers>, activeID: MutableRefObject<string | null>,
  turnToStop: (item: ConversationController | undefined) => string | undefined,
  send: (id: string, intent: 'stop', cause: string, operation?: string) => Promise<ConversationStopReply>) {
  const [notes, setNotes] = useState<Readonly<Record<string, StopNote | undefined>>>({});
  // The line belongs to the newest press, and its first ending stands: any other answer changes nothing.
  const update = useCallback((id: string, pressedAt: number, change: Partial<StopNote>) => {
    setNotes((all) => { const note = all[id]; return note?.pressedAt === pressedAt && following(note) ? { ...all, [id]: { ...note, ...change } } : all; });
    const shownFor = change.state && NOTE_MS[change.state];
    if (shownFor) setTimeout(() => setNotes((all) => all[id]?.pressedAt === pressedAt && all[id]?.state === change.state ? { ...all, [id]: undefined } : all), shownFor);
  }, []);
  const stop = async (target?: string, cause = 'stop_control'): Promise<void> => {
    const id = target ?? activeID.current; if (!id) return;
    const pressedAt = performance.now(); let operation = turnToStop(current.current[id]);
    setNotes((all) => ({ ...all, [id]: { text: 'Stopping.', state: 'stopping', pressedAt, operation, chat: current.current[id]?.title } }));
    const timeUp = setTimeout(() => {
      // An interrupted or held turn is told from one whose end has not arrived yet only by waiting this long.
      const item = current.current[id]; const gone = operationState(item, operation) !== undefined && !item.liveOperations.some((live) => live.operation_id === operation);
      update(id, pressedAt, gone ? { text: 'That turn is no longer running.', state: 'ended' } : { text: STOP_UNCONFIRMED, state: 'unconfirmed' });
    }, TIME_UP_MS);
    try {
      const reply = await send(id, 'stop', cause, operation);
      // "Not found" for a named turn only says that it is over: its real end is still to be read.
      if (reply.operation_id) { operation = reply.operation_id; update(id, pressedAt, { operation }); }
      else if (!operation) update(id, pressedAt, { text: 'Nothing was running.', state: 'ended' });
    } catch (error) {
      clearTimeout(timeUp); // The failure is the line now, and stays for its own time.
      const failure = typedErrorOf(error);
      update(id, pressedAt, { text: failure?.message || 'Stop failed. Press Stop again.', state: failure?.code === 'control-not-reached' ? 'unconfirmed' : 'failed' });
    }
  };
  useEffect(() => {
    for (const [id, note] of Object.entries(notes)) {
      const text = note && following(note) && END_TEXT[operationState(current.current[id], note.operation) ?? ''];
      if (text) update(id, note.pressedAt, { text, state: 'ended' });
    }
  });
  return { stop, notes };
}
