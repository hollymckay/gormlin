import { useCallback, useRef, type MutableRefObject } from 'react';
import type { HostClient } from '../bridge/client';
import type { ConversationHistoryItem } from '../bridge/generated/conversation.gen';
import { finishedTurns, keepNewestHistory, sameAttachment, turnBytes, type ConversationController } from './conversationControllerState';
import { leftScrolledUp } from './transcriptPosition';
import { typedErrorOf } from './transcriptModel';

/** What a chat's finished turns may weigh in the page, as the host sent them. Beyond it the older ones go; scrolling up reads them again. */
const KEPT_BYTES = 4 * 1024 * 1024;
/** This many of the newest turns always stay: more than any screen shows. */
const KEPT_TURNS = 20;

/**
 * Keeps an open chat from growing for as long as the page is open. A turn that ends stayed in the page until the chat was
 * loaded anew. When the finished turns weigh too much and nobody reads back in them, the newest are read from the host
 * once, only to learn where the page before them begins, and the older ones are let go. What stays is not touched, so
 * nothing on the screen changes.
 */
export function useTrimmedHistory(client: HostClient, current: MutableRefObject<Record<string, ConversationController>>,
  mutate: (id: string, apply: (item: ConversationController) => ConversationController) => void) {
  const readers = useRef(new Map<string, Set<() => boolean>>());
  const trimming = useRef(new Set<string>());
  /** A transcript on the screen says whether it stands scrolled up in the chat. */
  const watchReader = useCallback((id: string, scrolledUp: () => boolean) => {
    const known = readers.current.get(id) ?? new Set();
    known.add(scrolledUp); readers.current.set(id, known);
    return () => { known.delete(scrolledUp); if (known.size === 0) readers.current.delete(id); };
  }, []);
  const readBack = useCallback((id: string) => {
    const known = readers.current.get(id);
    return known === undefined ? leftScrolledUp(id) : [...known].some((scrolledUp) => scrolledUp());
  }, []);
  const trim = useCallback(async (id: string) => {
    const before = current.current[id]; const attachment = before?.attachment;
    if (!before?.hydrated || !attachment || !before.history || before.history.loadingOlder || trimming.current.has(id)) return;
    const known = finishedTurns(before);
    if (known.size + before.history.groups.length < 2 * KEPT_TURNS || turnBytes(before) <= KEPT_BYTES || readBack(id)) return;
    trimming.current.add(id);
    try {
      const items: ConversationHistoryItem[] = []; let cursor: string | undefined = '';
      do {
        const page = await client.conversationHistory({ conversation_id: id, older_cursor: cursor });
        items.unshift(...page.items); cursor = page.older_cursor;
      } while (cursor !== undefined && items.length < KEPT_TURNS);
      mutate(id, (latest) => sameAttachment(latest.attachment, attachment) && !latest.history?.loadingOlder && !readBack(id)
        ? keepNewestHistory(latest, known, items, cursor) : latest);
    } catch (error) {
      // The chat keeps what it has; the next finished turn tries again.
      void client.uiEvent({ level: 'info', event: 'chat.history.trim_failed', surface: 'chat', conversation_id: id,
        cause: typedErrorOf(error)?.code ?? 'history_read_failed' }).catch(() => undefined);
    } finally { trimming.current.delete(id); }
  }, [client, current, mutate, readBack]);
  return { trim, watchReader };
}
