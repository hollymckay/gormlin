import { useMemo, useRef } from 'react';
import type { PendingInboxChip } from './useConversationInbox';
import type { useConversationInbox } from './useConversationInbox';
import type { StopNote } from './useStopNotes';
import type { ConversationController } from './conversationControllerState';

type Inbox = ReturnType<typeof useConversationInbox>;
type InboxView = Omit<Inbox, 'chips' | 'busy'> & { readonly chips: readonly PendingInboxChip[]; readonly busy: boolean; readonly stopNote?: StopNote };

function sameChips(left: readonly PendingInboxChip[], right: readonly PendingInboxChip[]): boolean {
  return left.length === right.length && left.every((chip, index) => {
    const next = right[index];
    return chip.item === next.item && chip.held === next.held && chip.submitting === next.submitting
      && chip.error === next.error && chip.retryable === next.retryable && chip.restorable === next.restorable && chip.refused === next.refused;
  });
}

/** Keep the transcript's inbox props stable on unrelated shell renders, while forwarding actions to the latest controller. */
export function useStableInboxView(inbox: Inbox, activeId: string | null, active: ConversationController | null): InboxView {
  const current = useRef(inbox);
  current.current = inbox;
  const fresh = activeId === null ? [] : inbox.chips(activeId).filter((chip) => chip.item.state !== 'removed');
  const previous = useRef<readonly PendingInboxChip[]>(fresh);
  if (!sameChips(previous.current, fresh)) previous.current = fresh;
  const chips = previous.current;
  const busy = inbox.busy(active);
  const stopNote = activeId === null ? undefined : inbox.stopNotes[activeId];
  return useMemo(() => new Proxy({ ...inbox, chips, busy, stopNote } as InboxView, {
    get(target, key: keyof InboxView) {
      if (key === 'chips' || key === 'busy' || key === 'stopNote') return target[key];
      const value = current.current[key as keyof Inbox];
      return typeof value === 'function' ? value.bind(current.current) : value;
    },
  }), [chips, busy, stopNote]);
}
