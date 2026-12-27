import type { HostClient } from '../bridge/client';
import type { InboxItem } from '../bridge/conversationInboxClient';
import { newestQueuedMessage } from './pendingInboxLine';
import { typedErrorOf } from './transcriptModel';

type Announce = (level: 'polite' | 'assertive', message: string) => void;

/** Esc after the composer's hold, with an empty composer. A message the row
 * still calls Queued comes back to the composer, as it would during the hold;
 * only with nothing queued does Esc stop the running turn (gormlin_bugs:653);
 * with none running (`stop` undefined) it sends nothing.
 * Each decision is logged with its cause. */
export function escapeAfterHold(client: HostClient, conversationID: string, inbox: readonly InboxItem[],
  takeBack: (item: InboxItem) => Promise<void>, stop: (() => Promise<void>) | undefined, announce?: Announce): boolean {
  const queued = newestQueuedMessage(inbox);
  if (queued) {
    void client.uiEvent({ level: 'info', event: 'conversation.send.take_back', surface: 'chat', operation_id: queued.item_id,
      conversation_id: conversationID, cause: 'escape', fields: { decision: 'restore', item_state: queued.state } }).catch(() => undefined);
    void takeBack(queued).catch((error) => announce?.('assertive', typedErrorOf(error)?.message ?? 'The queued message could not be taken back.'));
    return true;
  }
  if (stop === undefined) {
    void client.uiEvent({ level: 'debug', event: 'conversation.stop.not_sent', surface: 'chat', conversation_id: conversationID,
      cause: 'nothing_running' }).catch(() => undefined);
    return true;
  }
  void stop().catch((error) => announce?.('assertive', typedErrorOf(error)?.message ?? 'Stop was not confirmed.'));
  return true;
}

/** Which control asked to stop a turn: Esc, the Stop control, or an interrupt, and for which turn.
 * The host log only saw "unattributed" before (gormlin_bugs:653). */
export function logStopRequest(client: HostClient, conversationID: string, intent: string, cause: string, operation?: string): void {
  void client.uiEvent({ level: 'info', event: 'conversation.stop.requested', surface: 'chat', conversation_id: conversationID,
    cause, operation_id: operation, fields: { intent, turn_named: operation !== undefined } }).catch(() => undefined);
}
