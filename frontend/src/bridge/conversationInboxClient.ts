import {
  SchemaConversationStop, SchemaInboxEdit, SchemaInboxList, SchemaInboxRemove, SchemaInboxSubmit,
} from './generated/conversationInbox.gen';
import type {
  Content, ConversationStopReply, InboxItem, InboxItemReply, InboxListReply, InboxRemoveRequest, InboxStopIntent, InboxSubmitRequest,
} from './generated/conversationInbox.gen';
import type { RouteModelChoice } from './routeModelChoiceClient';
import { runControl, type ControlMiss } from './controlCommand';

export type { InboxItem } from './generated/conversationInbox.gen';

/** The open conversation attachment a page request is made against. */
export interface ConversationScope {
  readonly conversation_id: string;
  readonly standing_agent_id: string;
  readonly head_id: string;
  readonly generation: number;
  readonly attachment_id: string;
  readonly attachment_revision: number;
  readonly endpoint_id?: string;
}

type Request = (kind: string, schema: string, payload: Record<string, unknown>, schemas: readonly string[], deadlineMs?: number) => Promise<unknown>;

const attachment = (scope: ConversationScope) =>
  ({ attachment_id: scope.attachment_id, attachment_revision: scope.attachment_revision, conversation_id: scope.conversation_id });

export const STOP_UNCONFIRMED = 'Gormlin has not confirmed the stop yet. You can press Stop again.';

// Replies come from Gormlin's own host and are typed by the generated wire layer.
export function conversationInboxRequests(request: Request) {
  const invoke = <R>(kind: 'query' | 'command', schema: string, payload: Record<string, unknown>, deadlineMs?: number) =>
    request(kind, schema, payload, [schema], deadlineMs) as Promise<R>;
  return {
    // Send now (interrupt) is a control press: bounded wait, one retry under the same item identity, then plain text.
    // Ordinary sends can retry the original item after a missing receipt.
    conversationInboxSubmit: async (conversationID: string, itemID: string, content: Content, mode: 'accumulate' | 'interrupt', routeModel?: RouteModelChoice, onMiss?: (miss: ControlMiss) => void): Promise<InboxItem> => {
      const payload = { conversation_id: conversationID, item_id: itemID, content, mode, route_model: routeModel } satisfies InboxSubmitRequest;
      const send = (deadlineMs?: number) => invoke<InboxItemReply>('command', SchemaInboxSubmit, payload, deadlineMs);
      return (mode === 'interrupt' ? await runControl(send, 'Your message is pending. You can retry this message.', onMiss) : await send(15_000)).item;
    },
    conversationInboxList: async (scope: ConversationScope): Promise<readonly InboxItem[]> =>
      (await invoke<InboxListReply>('query', SchemaInboxList, attachment(scope))).items,
    conversationInboxEdit: async (scope: ConversationScope, target: InboxItem, content: Content): Promise<InboxItem> =>
      (await invoke<InboxItemReply>('command', SchemaInboxEdit, { ...attachment(scope), item_id: target.item_id, expected_revision: target.revision, content })).item,
    conversationInboxRemove: async (target: InboxItem): Promise<InboxItem> =>
      (await invoke<InboxItemReply>('command', SchemaInboxRemove, { conversation_id: target.conversation_id, item_id: target.item_id } satisfies InboxRemoveRequest)).item,
    // Stop needs no attachment and no revision. It names the turn it was pressed for, so the host stops no other and a
    // missing reply may be asked for again; a press that cannot name its turn is sent once.
    conversationStop: (conversationID: string, intent: InboxStopIntent, operationID?: string, onMiss?: (miss: ControlMiss) => void) =>
      runControl((deadlineMs) => invoke<ConversationStopReply>('command', SchemaConversationStop, { conversation_id: conversationID, intent, operation_id: operationID }, deadlineMs),
        STOP_UNCONFIRMED, onMiss, operationID ? 2 : 1),
  };
}
