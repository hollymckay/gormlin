import { useCallback, useEffect, useRef, useState, type MutableRefObject } from 'react';
import { subscribeStateTopic } from '../bridge/stateTopic';
import type { HostClient } from '../bridge/client';
import type { InboxItem } from '../bridge/conversationInboxClient';
import type { ContentBlock } from '../bridge/generated/conversationInbox.gen';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import { mergeControllerFrames, runningTurn, scopeOf, type ConversationController } from './conversationControllerState';
import { hasComposerBusy, turnToStop } from './composerBusy';
import type { ConversationJournal } from './useConversationJournal';
import type { ComposerImage } from './composerTypes';
import { typedErrorOf } from './transcriptModel';
import type { SendAgainIntent } from './messageActions';
import { BUSY_SEND_HOLD_MS, sendHoldFor } from './sendHoldTiming';
import { reportControlMiss } from './controlMiss';
import { createReturnLedger, removeInboxItem, type InboxRemoval } from './inboxRemove';
import { inboxDeliveryUncertain, submissionFailure } from './pendingInboxLine';
import { inboxText, restoredInboxImages, returnUndeliveredMessage, withoutReturned } from './pendingInboxReturn';
import { accessSave } from './accessSave';
import { noteGoneMessage } from './goneInboxMessage';
import { escapeAfterHold, logStopRequest } from './inboxEscape';
import { useStopNotes } from './useStopNotes';
import type { TurnQuestions } from './useGlobalWorkObservation';

export interface PendingInboxChip {
  readonly item: InboxItem; readonly held: boolean; readonly submitting?: boolean; readonly error?: string;
  readonly retryable?: boolean; readonly restorable?: boolean; readonly refused?: boolean;
}
type Held = { chip: PendingInboxChip; images: readonly ComposerImage[]; phase: 'held' | 'submitting' | 'waiting' | 'relocated'; inFlight?: boolean; removed?: boolean; replyMissing?: boolean; mode: 'accumulate' | 'interrupt'; route?: RouteModelChoice; timer?: ReturnType<typeof setTimeout>; noAckTimer?: ReturnType<typeof setTimeout>;
  /** The access save this message was sent after: it goes only once that has succeeded. */ access?: Promise<unknown>;
  /** The person is editing it: nothing sends it until they save or leave the edit. */ editing?: boolean;
  /** Returned messages this one was written from. The host keeps them until it has this one. */ replaces?: readonly InboxItem[] };
type Announce = (level: 'polite' | 'assertive', message: string, clearIfCurrent?: string) => void;
const WAITING_FOR_DELIVERY = 'Message queued for delivery.';
function observeSendAgainItem(intents: Map<string, SendAgainIntent>, item: InboxItem): void {
  const intent = intents.get(item.item_id);
  if (!intent) return;
  if (item.operation_id) {
    intents.delete(item.item_id);
    intent.onOperationId(item.operation_id);
  } else if (item.state === 'failed' || item.state === 'removed') {
    intents.delete(item.item_id);
    intent.onFailure();
  }
}

function failSendAgain(intents: Map<string, SendAgainIntent>, itemID: string): void {
  const intent = intents.get(itemID);
  if (!intent) return;
  intents.delete(itemID);
  intent.onFailure();
}

export function useConversationInbox(client: HostClient, journal: ConversationJournal,
  activeID: MutableRefObject<string | null>, turns: TurnQuestions, announce?: Announce, holdMS = BUSY_SEND_HOLD_MS) {
  const { current, mutate, poll } = journal;
  const held = useRef(new Map<string, Held>());
  const sendAgainIntents = useRef(new Map<string, SendAgainIntent>());
  const [, rerender] = useState(0);
  const changed = () => rerender((revision) => revision + 1);
  const refreshing = useRef(new Set<string>());
  const again = useRef(new Set<string>());
  const returns = useRef(createReturnLedger()); // one take-back per message, shared by every surface that draws the queue
  // Messages the page put back into a chat's box. The host keeps them until the box is emptied, so a reload puts the text back again.
  const inBox = useRef(new Map<string, InboxItem[]>());
  const firstRead = useRef(new Set<string>()); const takeBack = useRef<(chip: PendingInboxChip) => Promise<void>>(async () => undefined);
  /** The host drops returned messages: the person cleared them, or the message written from them is there. */
  const retire = useCallback((items: readonly InboxItem[] = []) => {
    for (const item of items) void removeInboxItem(client, item).catch((error) => { void client.uiEvent({ level: 'warn', event: 'conversation.inbox.returned_not_dropped', surface: 'chat', conversation_id: item.conversation_id,
      cause: typedErrorOf(error)?.code ?? 'unavailable', fields: { item_id: item.item_id } }).catch(() => undefined); });
  }, [client]);
  /** The message is back in the box unsent, and with it the returned messages it was written from. */
  const backInBox = (local: Held) => {
    const id = local.chip.item.conversation_id;
    if (local.replaces?.length) inBox.current.set(id, [...local.replaces, ...inBox.current.get(id) ?? []]);
    local.replaces = undefined;
  };
  const refresh = useCallback(async (id: string) => {
    const controller = current.current[id]; const scope = controller && scopeOf(controller);
    if (!scope || !controller.hydrated) return;
    // A push that lands while a read is in flight is not dropped: one more read runs when this one settles.
    if (refreshing.current.has(id)) { again.current.add(id); return; }
    refreshing.current.add(id);
    try {
      const items = await client.conversationInboxList(scope);
      for (const item of items) observeSendAgainItem(sendAgainIntents.current, item);
      for (const item of items) if (item.state === 'delivered' && item.operation_id
        && ['pending', 'preparing'].includes((current.current[id]?.inbox ?? []).find((row) => row.item_id === item.item_id)?.state ?? '')) turns.ask(item.operation_id);
      const previous = new Map((current.current[id]?.inbox ?? []).map((item) => [item.item_id, item.state]));
      const settled = items.some((item) => ['delivered', 'failed'].includes(item.state)
        && ['pending', 'preparing'].includes(previous.get(item.item_id) ?? ''));
      const stillWaiting = Object.entries(current.current).some(([conversationID, entry]) =>
        (conversationID === id ? items : entry.inbox).some((item) => ['pending', 'preparing'].includes(item.state)));
      mutate(id, (latest) => mergeControllerFrames({ ...latest, inbox: items }, [], true));
      // A returned message the host no longer keeps was sent or cleared in another window: its text leaves this box too.
      const kept = inBox.current.get(id) ?? []; const gone = kept.filter((item) => !items.some((row) => row.item_id === item.item_id && row.state === 'failed'));
      if (gone.length > 0) { inBox.current.set(id, kept.filter((item) => !gone.includes(item))); mutate(id, (latest) => gone.reduce(withoutReturned, latest)); }
      if (settled && !stillWaiting) announce?.('polite', '', WAITING_FOR_DELIVERY);
      for (const item of items) {
        const local = held.current.get(item.item_id);
        if (local && local.timer === undefined && item.conversation_id === id && local.chip.item.conversation_id === id) { held.current.delete(item.item_id); retire(local.replaces); changed(); }
      }
    } catch (error) {
      const cause = typedErrorOf(error)?.code ?? 'unavailable';
      void client.uiEvent({ level: cause === 'reply-timeout' ? 'info' : 'warn', event: 'conversation.inbox.read_failed', surface: 'chat', conversation_id: id,
        cause }).catch(() => undefined);
    } finally { refreshing.current.delete(id); if (again.current.delete(id)) void refresh(id); }
  }, [announce, client, current, mutate, retire, turns]);
  // Inbox changes arrive as host pushes. The only other read is the first one for a hydrated conversation; a failed
  // read is not retried on a timer (the next push, or the next action that refreshes, reads again).
  useEffect(() => subscribeStateTopic(client, 'conversation.inbox', (scope) => { void refresh(scope); }), [client, refresh]);
  useEffect(() => {
    for (const [id, controller] of Object.entries(journal.controllers)) {
      const a = controller.attachment; if (a == null || !controller.hydrated) continue;
      const key = id + ':' + a.attachment_id + ':' + a.attachment_revision;
      if (firstRead.current.has(key)) continue;
      firstRead.current.add(key); void refresh(id);
    }
  }, [journal.controllers, refresh]);

  const submit = useCallback(async (id: string, itemID: string, mode: 'accumulate' | 'interrupt') => {
    const local = held.current.get(itemID);
    if (!local || local.inFlight || local.editing || local.phase === 'relocated') return;
    if (local.phase === 'held') {
      local.mode = mode;
      local.route = current.current[id]?.selectedRouteModel ?? undefined;
    }
    // Until its access save has succeeded the message stays held, and Esc or Edit still take it.
    if (local.access) {
      const access = local.access;
      const saved = await access.then(() => true, () => false);
      // Another press on the same message may have sent it, or taken a newer save, meanwhile.
      if (held.current.get(itemID) !== local || local.inFlight || local.editing || (local.access && local.access !== access)) return;
      local.access = undefined;
      if (!saved) {
        const error = 'Your message was not sent, because Gormlin could not confirm the access you chose.';
        local.phase = 'waiting'; local.chip = { ...local.chip, held: false, error, restorable: true, retryable: true };
        changed(); announce?.('assertive', error); return;
      }
    }
    if (local.timer !== undefined) clearTimeout(local.timer);
    local.timer = undefined;
    local.inFlight = true; local.phase = 'submitting'; local.chip = { ...local.chip, submitting: true, restorable: false, retryable: false }; changed();
    const submittedAt = Date.now();
    local.noAckTimer = setTimeout(() => {
      if (held.current.get(itemID) !== local || local.phase !== 'submitting') return;
      void client.uiEvent({ level: 'info', event: 'conversation.send.no_ack', surface: 'chat',
        operation_id: itemID, conversation_id: id,
        fields: { identity_kind: 'inbox_item_id', elapsed_ms: Date.now() - submittedAt, decision: 'no_ack' } }).catch(() => undefined);
    }, 5_000);
    try {
      const item = await client.conversationInboxSubmit(id, itemID, local.chip.item.content, local.mode, local.route,
        (miss) => { local.replyMissing = true; reportControlMiss(client, id, 'conversation.inbox.submit.v1', miss); });
      if (item.item_id !== itemID || item.conversation_id !== id) throw { code: 'submission-reply-mismatch' };
      clearTimeout(local.noAckTimer);
      // The person removed it while the host was taking it: remove what landed.
      if (held.current.get(itemID) !== local) {
        local.inFlight = false;
        if (local.removed) void removeInboxItem(client, item).catch((error) => {
          announce?.('assertive', typedErrorOf(error)?.message ?? 'Message removal was not confirmed.');
        }).finally(() => refresh(id));
        return;
      }
      retire(local.replaces); local.replaces = undefined;
      observeSendAgainItem(sendAgainIntents.current, item);
      if (item.state === 'delivered' && item.operation_id) turns.ask(item.operation_id);
      const destination = item.conversation_id;
      if (current.current[destination]?.hydrated) {
        held.current.delete(itemID);
        mutate(destination, (latest) => ({ ...latest, inbox: [...latest.inbox.filter((row) => row.item_id !== itemID), item] }));
      } else {
        local.phase = 'relocated'; local.chip = { item, held: false }; local.inFlight = false;
      }
      changed();
      announce?.('polite', item.state === 'pending' ? WAITING_FOR_DELIVERY : `Message ${item.state}.`);
      void refresh(destination); void poll(destination);
    } catch (error) {
      clearTimeout(local.noAckTimer);
      local.inFlight = false;
      const typed = typedErrorOf(error);
      const code = typed?.code ?? 'unclassified';
      const receipt = error as { delivery?: string; correlation_id?: string } | null; const unsent = receipt?.delivery === 'unsent';
      const outcome = submissionFailure(code, unsent, local.replyMissing);
      const { refused, restorable, retryable, replyMissing } = outcome;
      void client.uiEvent({ level: 'warn', event: 'conversation.send.reply_failed', surface: 'chat',
        operation_id: itemID, conversation_id: id, cause: code,
        fields: { identity_kind: 'inbox_item_id', correlation_id: receipt?.correlation_id ?? '', cause_type: typed?.causeType ?? '',
          elapsed_ms: Date.now() - submittedAt, decision: refused ? 'refused' : unsent ? 'unsent' : 'pending' } }).catch(() => undefined);
      if (held.current.get(itemID) !== local) { if (local.removed) void refresh(id); return; }
      local.replyMissing = replyMissing;
      if (refused && !replyMissing) failSendAgain(sendAgainIntents.current, itemID);
      const message = refused ? typed?.message || 'Gormlin refused this send.'
        : unsent && !replyMissing ? 'The message could not be sent. It is kept here.' : undefined;
      local.phase = 'waiting';
      local.chip = { ...local.chip, submitting: false, error: message, restorable, retryable, refused };
      changed();
      announce?.(message ? 'assertive' : 'polite', message ?? 'Message pending. You can retry this message.');
      void refresh(id);
    }
  }, [announce, client, current, mutate, poll, refresh, retire, turns]);
  const composerBusy = (controller: ConversationController | null | undefined): boolean => hasComposerBusy(controller,
    controller !== undefined && controller !== null && [...held.current.values()].some((local) =>
      local.chip.item.conversation_id === controller.id && local.phase === 'submitting'), turns.asked);
  // `target` names a conversation shown outside Chat (a Board pane); without it the active tab is meant.
  const send = useCallback((text: string, interrupt = false, sendAgain?: SendAgainIntent, target?: string): string | null => {
    const id = sendAgain?.conversationId ?? target ?? activeID.current; const controller = id === null ? undefined : current.current[id];
    if (!id) return null;
    const busy = composerBusy(controller);
    if (controller?.modelChoiceInitialized && !controller.selectedRouteModel && !busy) {
      announce?.('assertive', 'Choose a provider model before sending.'); return null;
    }
    const images = sendAgain === undefined ? controller?.images ?? [] : [];
    if (images.some((image) => image.state !== 'ready' || !image.canonical)) {
      announce?.('assertive', 'Resolve or remove the attached images before sending.'); return null;
    }
    // Page-built canonical blocks: typed text, the composer's canonical images, or a message being sent again.
    const blocks: ContentBlock[] = sendAgain?.contentBlocks.length ? [...sendAgain.contentBlocks] as unknown as ContentBlock[] : [
      ...(text.trim() ? [{ type: 'text' as const, text }] : []),
      ...images.map((image) => image.canonical as unknown as ContentBlock),
    ];
    if (blocks.length === 0) return null;
    const itemID = crypto.randomUUID();
    const content: InboxItem['content'] = { blocks };
    const item: InboxItem = { item_id: itemID, conversation_id: id, content, origin: 'operator', state: 'pending', revision: 0, arrival_sequence: 0, created_at: new Date().toISOString() };
    if (sendAgain !== undefined) sendAgainIntents.current.set(itemID, sendAgain);
    const hold = sendHoldFor(busy, interrupt, holdMS);
    const local: Held = { chip: { item, held: hold.ms > 0 }, images, phase: 'held', mode: interrupt ? 'interrupt' : 'accumulate', access: accessSave(id) };
    if (sendAgain === undefined) { local.replaces = inBox.current.get(id); inBox.current.delete(id); }
    held.current.set(itemID, local);
    if (sendAgain === undefined) mutate(id, (latest) => ({ ...latest, draft: '', images: latest.images.filter((image) => !images.some((sent) => sent.id === image.id)) }));
    // The decision and its cause: held (idle or busy) so Esc can cancel it, or sent now (interrupt, or the hold is configured off).
    void client.uiEvent({ level: 'info', event: 'conversation.send.hold', surface: 'chat', operation_id: itemID, conversation_id: id,
      cause: hold.ms > 0 ? `${hold.kind}_hold` : hold.kind === 'interrupt' ? 'interrupt_send' : 'hold_disabled',
      fields: { decision: hold.ms > 0 ? 'hold' : 'send_now', hold_kind: hold.kind, hold_ms: hold.ms } }).catch(() => undefined);
    if (hold.ms > 0) local.timer = setTimeout(() => { void submit(id, itemID, 'accumulate'); }, hold.ms);
    else void submit(id, itemID, interrupt ? 'interrupt' : 'accumulate');
    changed(); return itemID;
  }, [activeID, announce, client, current, holdMS, mutate, submit]);
  const sendStop = useCallback(async (id: string, intent: 'stop' | 'interrupt', cause: string, operation?: string) => {
    logStopRequest(client, id, intent, cause, operation); // Stop needs no attachment scope and no hydrated controller: nothing to wait for.
    const reply = await client.conversationStop(id, intent, operation, (miss) => reportControlMiss(client, id, 'conversation.stop.v1', miss)); void poll(id); void refresh(id); return reply;
  }, [client, current, poll, refresh]);
  const { stop, notes: stopNotes } = useStopNotes(current, activeID, (item) => turnToStop(item, turns.asked), sendStop);
  const interrupt = useCallback(async (target?: string) => {
    const id = target ?? activeID.current; if (!id) return;
    // The interrupt is on the wire first; held messages are submitted beside it, never before it, and a failed
    // submit does not hold the interrupt back.
    const stopped = sendStop(id, 'interrupt', 'send_now', runningTurn(current.current[id]));
    const submits = [...held.current].filter(([, local]) => local.chip.item.conversation_id === id && local.phase === 'held').map(([key]) => submit(id, key, 'accumulate'));
    const [stopResult] = await Promise.allSettled([stopped, ...submits]);
    if (stopResult.status === 'rejected') throw stopResult.reason;
  }, [activeID, sendStop, submit]);
  const escape = useCallback((target?: string): boolean => {
    const id = target ?? activeID.current; if (!id) return false;
    const locals = [...held.current.values()].filter((local) => local.chip.item.conversation_id === id && local.phase === 'held');
    const local = locals[locals.length - 1];
    if (local) {
      clearTimeout(local.timer); held.current.delete(local.chip.item.item_id); backInBox(local); changed();
      failSendAgain(sendAgainIntents.current, local.chip.item.item_id);
      const text = local.chip.item.content.blocks.filter((block) => block.type === 'text').map((block) => block.text).join('\n');
      mutate(id, (latest) => ({ ...latest, draft: [text, latest.draft].filter(Boolean).join('\n'), images: [...local.images, ...latest.images] }));
      void client.uiEvent({ level: 'info', event: 'conversation.send.hold_cancelled', surface: 'chat', operation_id: local.chip.item.item_id,
        conversation_id: id, cause: 'escape', fields: { decision: 'restore', images_restored: local.images.length } }).catch(() => undefined);
      announce?.('polite', 'Send cancelled. Message and attachments restored.'); return true;
    }
    const controller = current.current[id]; if (controller?.draft.trim() || controller?.images.length) return true;
    return escapeAfterHold(client, id, controller?.inbox ?? [], (item) => takeBack.current({ item, held: false }), composerBusy(controller) ? () => stop(id, 'escape') : undefined, announce);
  }, [activeID, announce, client, current, mutate, stop]);
  const edit = useCallback(async (chip: PendingInboxChip, text: string) => {
    const item = chip.item; const local = held.current.get(item.item_id);
    const content: InboxItem['content'] = { blocks: [...(text.trim() ? [{ type: 'text' as const, text }] : []), ...item.content.blocks.filter((block) => block.type !== 'text')] };
    if (local) {
      if (local.phase !== 'held') throw new Error('This message is already being sent. Your edits are still here.');
      local.editing = false;
      local.chip = { ...local.chip, item: { ...item, content } }; changed(); await submit(item.conversation_id, item.item_id, 'accumulate'); return;
    }
    const controller = current.current[item.conversation_id]; const scope = controller && scopeOf(controller);
    if (!scope) return;
    try { await client.conversationInboxEdit(scope, item, content); }
    finally { await refresh(item.conversation_id); }
  }, [client, current, refresh, submit]);
  const remove = useCallback(async (chip: PendingInboxChip): Promise<InboxRemoval> => {
    const item = chip.item; const local = held.current.get(item.item_id);
    // The person can always take their own message back: held, in flight, or waiting for delivery.
    if (local) { clearTimeout(local.timer); clearTimeout(local.noAckTimer); held.current.delete(item.item_id); failSendAgain(sendAgainIntents.current, item.item_id); changed(); }
    if (local?.phase === 'held' || local?.chip.restorable) { retire(local.replaces); return 'removed'; }
    if (local) local.removed = true;
    try { const removal = await removeInboxItem(client, item); retire(local?.replaces); return removal; }
    catch (error) {
      // Keep the recoverable draft if the host cannot confirm withdrawal.
      if (local) {
        local.removed = false;
        if (!local.inFlight) {
          local.phase = 'waiting';
          local.chip = { ...local.chip, submitting: false };
        }
        held.current.set(item.item_id, local); changed();
      }
      throw error;
    }
    finally { await refresh(item.conversation_id); }
  }, [client, refresh, retire]);
  const chips = (id: string | null): readonly PendingInboxChip[] => id === null ? [] : [...new Map<string, PendingInboxChip>([
    ...[...held.current.values()].filter((local) => local.chip.item.conversation_id === id).map((local) => ({ ...local.chip, held: local.phase === 'held' })),
    ...(current.current[id]?.inbox ?? []).filter((item) => ['pending', 'preparing', 'failed'].includes(item.state) || (item.state === 'removed' && item.cause)).map((item) => ({ item, held: false })),
  ].map((chip) => [chip.item.item_id, chip] as const)).values()];
  const pauseEdit = (chip: PendingInboxChip) => { const local = held.current.get(chip.item.item_id); if (local?.phase === 'held') { clearTimeout(local.timer); local.timer = undefined; local.editing = true; changed(); } };
  const cancelEdit = (chip: PendingInboxChip) => { const local = held.current.get(chip.item.item_id); if (local) local.editing = false; if (local?.phase === 'held') void submit(chip.item.conversation_id, chip.item.item_id, 'accumulate'); };
  // Automatic recovery already knows the message was undelivered. Manual removal does not.
  const restoreToComposer = async (chip: PendingInboxChip, editedText?: string, automatic = false): Promise<InboxRemoval | undefined> => {
    const id = chip.item.conversation_id; const controller = current.current[id]; if (!controller) return undefined;
    const local = held.current.get(chip.item.item_id);
    if ((chip.held || chip.restorable) && !local) throw new Error('This message is no longer an unsent draft.');
    if (inboxDeliveryUncertain(chip.item) || (local && local.phase !== 'held' && !local.chip.restorable)) throw new Error('This message may already be on its way.');
    if (local) backInBox(local);
    const keep = automatic && !local && chip.item.state === 'failed';
    const removal = !keep && (chip.item.state === 'failed' || local || editedText !== undefined) ? await remove(chip) : 'removed';
    const text = editedText ?? inboxText(chip.item);
    if (!automatic && removal === 'already-gone') {
      noteGoneMessage(current.current[id] ?? controller, chip.item.item_id, text, mutate, announce); return removal;
    }
    const restored = restoredInboxImages(chip.item, controller);
    mutate(id, (latest) => ({ ...latest, draft: [latest.draft, text].filter(Boolean).join('\n'), images: [...latest.images, ...restored.filter((image) => !latest.images.some((old) => old.canonical?.uri === image.canonical?.uri))] }));
    if (keep) inBox.current.set(id, [...inBox.current.get(id) ?? [], chip.item]);
    announce?.('polite', 'Message restored to the composer. It has not been sent.');
    return removal;
  };
  /** The person changed the box. Without text and files it is cleared: the host drops the messages that were in it. */
  const boxChanged = (id: string) => {
    const controller = current.current[id]; if (!controller || controller.draft.trim() !== '' || controller.images.length > 0) return;
    const items = inBox.current.get(id); inBox.current.delete(id); retire(items);
  };
  const restore = async (chip: PendingInboxChip, editedText?: string) => {
    if (!returns.current.claim(chip.item.item_id, false)) throw new Error('This message is already back in the composer.');
    if (await restoreToComposer(chip, editedText) === 'removed') returns.current.markReturned(chip.item.item_id);
  }; takeBack.current = (chip) => restore(chip, inboxText(chip.item)); // Esc's take-back removes the queued copy first
  // The page takes an undelivered message back itself, once per message.
  const returnUndelivered = (chip: PendingInboxChip) => returnUndeliveredMessage(returns.current, chip, () => restoreToComposer(chip, undefined, true));
  const hasLocal = (id: string) => [...held.current.values()].some((local) => local.chip.item.conversation_id === id);
  const detached = (active: string | null) => [...held.current.values()].filter((local) => active === null || local.chip.item.conversation_id !== active || !current.current[active]?.attachment).map((local) => ({ chip: local.chip, images: local.images, saved: local.phase === 'relocated' }));
  return { send, boxChanged, busy: composerBusy, stop, stopNotes, interrupt, escape, edit, remove, restore, returnUndelivered, pauseEdit, cancelEdit, chips, hasLocal, detached,
    retry: async (chip: PendingInboxChip) => {
      const local = held.current.get(chip.item.item_id);
      if (local?.chip.retryable) { local.access = accessSave(chip.item.conversation_id); local.chip = { ...local.chip, error: undefined }; changed(); await submit(chip.item.conversation_id, chip.item.item_id, local.mode); }
    } };
}
