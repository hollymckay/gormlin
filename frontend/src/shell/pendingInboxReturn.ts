import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import type { InboxItem } from '../bridge/conversationInboxClient';
import type { ComposerImage } from './composerTypes';
import type { ConversationController } from './conversationControllerState';
import type { InboxRemoval, ReturnLedger } from './inboxRemove';
import type { PendingInboxChip } from './useConversationInbox';

/** The text of a queued message, as the composer sees it. */
export const inboxText = (item: InboxItem): string =>
  item.content.blocks.filter((block) => block.type === 'text').map((block) => block.text).join('\n');

/** The box without a returned message that was sent or cleared in another window. Text the person has changed stays. */
export function withoutReturned(controller: ConversationController, item: InboxItem): ConversationController {
  const text = inboxText(item); const lines = `\n${controller.draft}\n`; const at = lines.indexOf(`\n${text}\n`);
  if (text !== '' && at < 0) return controller;
  const uris = new Set(item.content.blocks.map((block) => (block as { uri?: string }).uri).filter(Boolean));
  return { ...controller, draft: text === '' ? controller.draft : (lines.slice(0, at) + lines.slice(at + text.length + 1)).slice(1, -1),
    images: controller.images.filter((image) => !uris.has(image.canonical?.uri)) };
}

/** The composer images a restored message carries back with its text. */
export function restoredInboxImages(item: InboxItem, controller: ConversationController): ComposerImage[] {
  return item.content.blocks.filter((block) => block.type === 'image' || block.type === 'document').map((block) => {
    const canonical = block as unknown as NonNullable<ComposerImage['canonical']>;
    return { id: crypto.randomUUID(), requestId: crypto.randomUUID(), filename: canonical.filename, mediaType: canonical.media_type,
      size: canonical.size, offset: canonical.size, state: 'ready', canonical,
      // Ready canonical objects are read by URI; this placeholder is never uploaded.
      file: new File([], canonical.filename, { type: canonical.media_type }), fileSource: 'host-placeholder',
      capture: { controllerId: controller.id, conversation_id: controller.id, standing_agent_id: controller.coordinate.standing_agent_id,
        head_id: controller.coordinate.head_id, generation: controller.coordinate.generation, page_token: 'restored-inbox-object',
        surface_target_id: '', surface_generation: 0, attachment_id: controller.attachment?.attachment_id ?? '', attachment_revision: controller.attachment?.attachment_revision ?? 0, draft_id: crypto.randomUUID() } };
  });
}

/** The page's own take-back of a message the host did not deliver. It happens
 * once per message, and the receipt says what the host still held: a message
 * the host no longer has queued is 'already_gone', not a failure. */
export async function returnUndeliveredMessage(ledger: ReturnLedger, chip: PendingInboxChip,
  takeBack: () => Promise<InboxRemoval | undefined>): Promise<void> {
  if (!ledger.claim(chip.item.item_id, true)) return;
  try {
    const removal = await takeBack();
    if (removal === undefined) return;
    ledger.markReturned(chip.item.item_id);
    reportActiveUIEvent({ level: 'info', event: 'chat.inbox.undelivered_returned_to_composer', surface: 'chat',
      fields: { item_id: chip.item.item_id, cause: chip.item.cause ?? '',
        decision: removal === 'already-gone' ? 'already_gone' : 'returned' } });
  } catch (failure) {
    reportActiveUIEvent({ level: 'warn', event: 'chat.inbox.undelivered_return_failed', surface: 'chat',
      cause: bridgeFailureText(failure), fields: { item_id: chip.item.item_id } });
  }
}
