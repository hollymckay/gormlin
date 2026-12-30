import { useCallback, useEffect, useRef, useState } from 'react';
import type { TabEffectGuard } from './conversationTabRecovery';
import type { RecoveryContext } from '../bridge/reconnectController';
import type { HostClient, HostReady } from '../bridge/client';
import type { ConversationFrame } from '../bridge/generated/conversation.gen';
import { subscribeViewerFramePages } from './viewerFramePage';
import { typedErrorOf } from './transcriptModel';
import { journalContractFault } from './journalContractFault';
import { mergeJournalPage } from './conversationJournalPage';
import { hydrateController, mergeControllerFrames, parkController, sameAttachment, sameModelChoiceObservation, observedModelChoice, scopeOf, type ConversationController } from './conversationControllerState';
import { mergeNoticeHistory, noticeFromRow } from './conversationNotices';
import { subscribeStateTopic } from '../bridge/stateTopic';
import { noteOpenTiming } from './conversationOpenTimings';
import { useOlderConversationHistory } from './useOlderConversationHistory';
import { useTrimmedHistory } from './useTrimmedHistory';
import { readDeferredStartupChoices } from './desktopHostReady';
import { installHistoryItemReader } from './historyResultExpand';

/** The reads one conversation refresh runs. A host push names the one that moved; hydration and explicit polls run all. */
type Parts = { readonly frames?: boolean; readonly choice?: boolean; readonly notices?: boolean }; const ALL: Parts = { frames: true, choice: true, notices: true };

export function useConversationJournal(client: HostClient,
  onCommittedHeadAdvanced?: (conversationId: string, headId: string, generation: number) => void, managedRecovery = false) {
  const [controllers, setControllers] = useState<Record<string, ConversationController>>({});
  const current = useRef<Record<string, ConversationController>>({});
  const epochs = useRef(new Map<string, number>());
  const recoveryContext = useRef<RecoveryContext>();
  const managedBusy = useRef(managedRecovery);
  const wanted = useRef(new Map<string, Parts>());
  const running = useRef(new Map<string, Promise<void>>());
  const requested = useRef(new Set<string>());
  const hydrating = useRef(new Set<string>());
  const startupChoices = useRef(new Map<string, HostReady>());
  // A transcript loads only for a conversation somebody opened: hydrate() is the open, park() undoes it. An attached controller alone is not read.
  const opened = useRef(new Set<string>()); const skipped = useRef(new Set<string>());
  const alive = useRef(true);
  const retainedNotices = useRef(new Set<string>());
  const write = useCallback((update: (items: Record<string, ConversationController>) => Record<string, ConversationController>) => {
    if (!alive.current) return; const next = update(current.current);
    if (next === current.current) return; current.current = next; setControllers(next);
  }, []);
  const mutate = useCallback((id: string, update: (item: ConversationController) => ConversationController) =>
    write((items) => { const previous = items[id]; if (previous === undefined) return items;
      const next = update(previous); return next === previous ? items : { ...items, [id]: next }; }), [write]);
  const loadOlderHistory = useOlderConversationHistory(client, current, mutate, alive, epochs);
  const { trim, watchReader } = useTrimmedHistory(client, current, mutate);
  // A tool result a history page shortened is read back whole through this client (ToolCallRow's Show full output).
  useEffect(() => installHistoryItemReader((ref, toolCallId) => client.conversationHistory({ conversation_id: ref.conversationId, older_cursor: '', expand_entry_id: ref.entryId, expand_tool_call_id: toolCallId })), [client]);
  const ingest = useCallback((id: string, frames: readonly ConversationFrame[], scannedThrough?: number) => {
    if (current.current[id] === undefined) return;
    const advanced: { coordinate: ConversationController['coordinate'] | null } = { coordinate: null };
    mutate(id, (item) => {
      const merged = mergeJournalPage(item, frames, scannedThrough);
      const next = merged.controller;
      if (merged.scanOnly) void client.uiEvent({ level: 'debug', event: 'conversation.journal.page_unchanged', surface: 'chat', conversation_id: id, cause: 'scan_cursor_only', fields: { scanned_through: scannedThrough ?? null } }).catch(() => undefined);
      if (next.coordinate.generation > item.coordinate.generation) advanced.coordinate = next.coordinate;
      return next;
    });
    if (advanced.coordinate) { onCommittedHeadAdvanced?.(id, advanced.coordinate.head_id, advanced.coordinate.generation); void trim(id); }
  }, [client, mutate, onCommittedHeadAdvanced, trim]);
  const acknowledge = useCallback(async (id: string, guard?: TabEffectGuard) => {
    guard?.check(); if (!alive.current) return;
    const item = current.current[id]; const a = item?.attachment;
    if (!item?.hydrated || a == null || item.throughSequence <= a.acknowledged_sequence) return;
    const through = item.throughSequence;
    await client.conversationAck({ attachment_id: a.attachment_id, attachment_revision: a.attachment_revision,
      conversation_id: id, through_sequence: through });
    guard?.check();
    mutate(id, (latest) => !sameAttachment(latest.attachment, a) ? latest : { ...latest,
      attachment: { ...a, acknowledged_sequence: Math.max(latest.attachment!.acknowledged_sequence, through) } });
  }, [client, mutate]);
  const hydrate = useCallback(async (id: string, guard?: TabEffectGuard) => {
    guard?.check();
    if (managedRecovery && !guard) throw new Error('Managed hydration requires a tab guard.');
    const before = current.current[id]; const a = before?.attachment;
    if (guard && (!alive.current || a == null)) throw new Error('Required hydration attachment is unavailable.');
    if (!alive.current || a == null || (!guard && hydrating.current.has(id))) return;
    hydrating.current.add(id); opened.current.add(id);
    const epoch = (epochs.current.get(id) ?? 0) + 1; epochs.current.set(id, epoch);
    const began = performance.now(), ready = client.lastReady();
    try {
      const reply = await client.conversationHydrate({ conversation_id: id,
        attachment_id: a.attachment_id, attachment_revision: a.attachment_revision });
      guard?.check();
      if (!alive.current || epochs.current.get(id) !== epoch) { if (guard) throw new Error('Hydration superseded.'); return; }
      let invalidChoiceProjection = false;
      const advanced: { coordinate: ConversationController['coordinate'] | null } = { coordinate: null };
      mutate(id, (item) => {
        guard?.check();
        if (!sameAttachment(item.attachment, a)) return item;
        const deferred = ready?.chat_only === true && reply.model_choice === null;
        if (deferred) startupChoices.current.set(id, ready);
        const hydrated = hydrateController(item, reply, !deferred && sameModelChoiceObservation(item, before));
        if (hydrated.coordinate.generation > item.coordinate.generation) advanced.coordinate = hydrated.coordinate;
        invalidChoiceProjection = !deferred && hydrated.modelChoiceProjectionInvalid;
        return hydrated;
      });
      if (advanced.coordinate) onCommittedHeadAdvanced?.(id, advanced.coordinate.head_id, advanced.coordinate.generation);
      if (invalidChoiceProjection) void client.uiEvent({ level: 'warn', event: 'conversation.hydration.model_choice_invalid',
        surface: 'chat', conversation_id: id, cause: 'schema_invalid' }).catch(() => undefined);
      await acknowledge(id, guard);
      guard?.check();
    } catch (error) {
      if (guard) { guard.check(); throw error; }
      const fault = journalContractFault(error);
      if (alive.current && epochs.current.get(id) === epoch) mutate(id, (item) => sameAttachment(item.attachment, a)
        ? { ...item, stale: fault ?? 'Saved conversation could not be loaded. Refresh saved state to try again.' } : item);
    } finally { hydrating.current.delete(id); noteOpenTiming(id, 'ms_hydrate', performance.now() - began); }
  }, [acknowledge, client, mutate, onCommittedHeadAdvanced]);
  const refreshChoice = useCallback(async (id: string, guard?: TabEffectGuard) => {
    guard?.check();
    const before = current.current[id]; const a = before?.attachment;
    if (!alive.current || !before?.hydrated || a == null || client.lastReady()?.chat_only === true) return;
    try {
      const choice = await client.conversationModelChoiceRead({ conversation_id: id });
      guard?.check();
      if (choice.revision < before.modelChoiceRevision) throw new Error('The host returned an older saved model choice.');
      let recovered = false;
      mutate(id, (item) => {
        guard?.check();
        if (!sameAttachment(item.attachment, a) || !sameModelChoiceObservation(item, before)) return item;
        recovered = item.modelChoiceProjectionInvalid;
        return observedModelChoice(item, choice);
      });
      if (recovered) void client.uiEvent({ level: 'info', event: 'conversation.model_choice.read_recovered',
        surface: 'chat', conversation_id: id }).catch(() => undefined);
    } catch (error) {
      if (guard) { guard.check(); throw error; }
      const cause = typedErrorOf(error)?.code ?? (error instanceof Error && error.message.startsWith('The host returned an invalid conversation model choice.')
        ? 'invalid_choice_reply' : error instanceof Error && error.message === 'The host returned an older saved model choice.'
          ? 'stale_choice_reply' : 'unavailable');
      if (alive.current) {
        // A late failure cannot invalidate a newer pick/attachment; epoch advancement also fences older replies.
        let failed = false;
        mutate(id, (item) => {
          if (!sameAttachment(item.attachment, a) || !sameModelChoiceObservation(item, before) || item.modelChoiceProjectionInvalid) return item;
          failed = true;
          return { ...item, modelChoiceProjectionInvalid: true, modelChoiceEpoch: item.modelChoiceEpoch + 1 };
        });
        if (failed) void client.uiEvent({ level: cause === 'reply-timeout' ? 'info' : 'warn', event: 'conversation.model_choice.read_failed',
          surface: 'chat', conversation_id: id, cause }).catch(() => undefined);
      }
    }
  }, [client, mutate]);
  /** Reads the saved frames after the scan cursor (and hydrates first when the conversation has never been read). */
  const readFrames = useCallback(async (id: string, isLive: () => boolean, guard?: TabEffectGuard) => {
    for (let pageNumber = 0; pageNumber < 10; pageNumber += 1) {
      guard?.check();
      const before = current.current[id]; const a = before?.attachment;
      if (a == null) return;
      if (!before.hydrated && !opened.current.has(id)) {
        if (!skipped.current.has(id)) { skipped.current.add(id); console.info('conversation.journal.dormant_not_read', id, 'cause: never opened'); }
        return;
      }
      if (!before.hydrated) { await hydrate(id, guard); if (!isLive() || current.current[id]?.hydrated !== true) return; continue; }
      const page = await client.conversationFrames({ conversation_id: id,
        attachment_id: a.attachment_id, attachment_revision: a.attachment_revision,
        after_sequence: before.scannedSequence, limit: 100 });
      guard?.check();
      if (!isLive() || !sameAttachment(current.current[id]?.attachment ?? null, a)) return;
      if (!Number.isSafeInteger(page.through_sequence) || page.through_sequence < before.scannedSequence
        || page.has_more && page.through_sequence === before.scannedSequence
        || page.frames.some((frame) => !Number.isSafeInteger(frame.conversation_sequence)
          || frame.conversation_sequence <= before.scannedSequence || frame.conversation_sequence > page.through_sequence)) {
        throw new Error('Saved frame replay returned an invalid scan cursor.');
      }
      // Merge into the latest state; a live frame or hydration may arrive during the page request.
      ingest(id, page.frames, page.through_sequence);
      await acknowledge(id, guard);
      guard?.check();
      if (!isLive()) return;
      if (!page.has_more) return;
      if (pageNumber === 9) {
        // Continue a finite backlog without needing a new push. Yield between bounded batches.
        wanted.current.set(id, { ...wanted.current.get(id), frames: true });
        await new Promise<void>((resolve) => window.setTimeout(resolve, 0));
      }
    }
  }, [acknowledge, client, hydrate, ingest]);
  const readNotices = useCallback(async (id: string, isLive: () => boolean) => {
    const item = current.current[id]; const scope = item && scopeOf(item);
    if (!item?.hydrated || !scope) return;
    // Upgrade old local stacks; stable event IDs make retry idempotent and preserve occurrence history.
    for (const row of item.notices) {
      if (!isLive()) return;
      const notice = noticeFromRow(item, row); if (!notice) continue;
      for (const occurrence of notice.occurrences) if (!retainedNotices.current.has(occurrence.event_id)) {
        await client.conversationNoticeRecord(scope, notice, occurrence.event_id);
        if (!isLive()) return;
        retainedNotices.current.add(occurrence.event_id);
      }
    }
    const notices = await client.conversationNoticeList(scope);
    if (!isLive()) return;
    mutate(id, (latest) => mergeControllerFrames({ ...latest, notices: mergeNoticeHistory(latest, notices) }, [], true));
  }, [client, mutate]);
  const readParts = useCallback(async (id: string, parts: Parts, guard?: TabEffectGuard) => {
    const attachment = current.current[id]?.attachment;
    const isLive = () => (!guard || guard.isCurrent()) && alive.current && sameAttachment(current.current[id]?.attachment ?? null, attachment ?? null);
    try {
      if (parts.frames) await readFrames(id, isLive, guard);
      guard?.check(); if (!isLive()) { if (guard) throw new Error('Journal attachment changed.'); return; }
      if (parts.choice) await refreshChoice(id, guard);
      guard?.check(); if (!isLive()) { if (guard) throw new Error('Journal attachment changed.'); return; }
      if (parts.notices) await readNotices(id, isLive);
      guard?.check();
    } catch (error) {
      if (guard) { guard.check(); throw error; }
      const fault = journalContractFault(error);
      if (isLive()) mutate(id, (item) => ({ ...item, stale: fault ?? 'Saved conversation refresh is incomplete. Refresh the conversation to try again.' }));
    }
  }, [mutate, readFrames, readNotices, refreshChoice]);
  /** Runs the named reads for one conversation; pushes that arrive while it runs are merged into one follow-up run. */
  const request = useCallback((id: string, parts: Parts): Promise<void> => {
    if (!alive.current || current.current[id]?.attachment == null) return Promise.resolve();
    wanted.current.set(id, { ...wanted.current.get(id), ...parts });
    if (managedRecovery && (managedBusy.current || !recoveryContext.current?.isCurrent())) return Promise.resolve();
    const existing = running.current.get(id);
    if (existing) return existing;
    const run = (async () => {
      while (alive.current && wanted.current.has(id)) {
        if (managedRecovery && managedBusy.current) break;
        const next = wanted.current.get(id)!; wanted.current.delete(id);
        const context = recoveryContext.current;
        const guard = context && { context, selectionEpoch: 0,
          isCurrent: () => !managedBusy.current && !context.signal.aborted && context.isCurrent(),
          check() { if (!this.isCurrent()) throw new Error('Journal connection expired.'); } };
        try { await readParts(id, next, guard); } catch (error) {
          if (guard?.isCurrent()) console.warn('conversation.journal.read_failed', typedErrorOf(error)?.code ?? 'read-failed');
        }
      }
    })().finally(() => { running.current.delete(id); });
    running.current.set(id, run);
    return run;
  }, [readParts, managedRecovery]);
  const poll = useCallback((id: string) => request(id, ALL), [request]);
  const readStartupChoices = useCallback(() => {
    readDeferredStartupChoices(client.lastReady(), startupChoices.current, (id) => { void request(id, { choice: true }); });
  }, [client, request]);
  useEffect(() => {
    alive.current = true;
    const unsubscribe = [
      client.subscribeHostReady(readStartupChoices),
      subscribeViewerFramePages(client, (id) => opened.current.has(id) ? current.current[id] : undefined,
        ingest, (id) => { void request(id, { frames: true }); }, acknowledge),
      // A conversation whose last read failed, or whose saved model choice could not be read, is read in full on its next push.
      subscribeStateTopic(client, 'conversation.frames', (scope) => {
        const item = current.current[scope];
        void request(scope, item?.stale || item?.modelChoiceProjectionInvalid ? ALL : { frames: true });
      }),
      subscribeStateTopic(client, 'conversation.notices', (scope) => { void request(scope, { notices: true }); }),
      // A scope of "*" is the settings default, which every conversation's choice may reflect.
      subscribeStateTopic(client, 'conversation.model_choice', (scope) => {
        for (const id of scope === '*' ? Object.keys(current.current) : [scope]) void request(id, { choice: true });
      }),
    ];
    return () => { alive.current = false; for (const stop of unsubscribe) stop(); };
  }, [acknowledge, client, ingest, request, readStartupChoices]);
  useEffect(() => {
    if (managedRecovery) return;
    readStartupChoices(); // Also handles an early hydration reply arriving after the full ready event.
    for (const [id, item] of Object.entries(controllers)) {
      const a = item.attachment; if (a == null || item.hydrated || !opened.current.has(id)) continue;
      const key = id + ':' + a.attachment_id + ':' + a.attachment_revision;
      if (requested.current.has(key)) continue;
      requested.current.add(key);
      void request(id, ALL).finally(() => { if (current.current[id]?.hydrated !== true) requested.current.delete(key); });
    }
  }, [controllers, request, managedRecovery, readStartupChoices]);
  const prepareRecovery = useCallback((context: RecoveryContext) => {
    recoveryContext.current = context; managedBusy.current = true;
    epochs.current.forEach((value, id) => epochs.current.set(id, value + 1));
    if (context.resetProcessCursors) {
      retainedNotices.current.clear();
      write(items => Object.fromEntries(Object.entries(items).map(([id, item]) => [id, { ...item,
        history: null, frameLog: [], scannedSequence: 0, snapshotSequence: 0, throughSequence: 0, hydrated: false }])));
    }
  }, [write]);
  const hydrateGuarded = useCallback(async (id: string, guard: TabEffectGuard) => {
    const chatOnly = client.lastReady()?.chat_only === true;
    await hydrate(id, guard); guard.check();
    if (chatOnly) { wanted.current.set(id, ALL); return; }
    const began = performance.now();
    do { wanted.current.delete(id); await readParts(id, ALL, guard); guard.check(); }
    while (wanted.current.has(id));
    noteOpenTiming(id, 'ms_parts', performance.now() - began);
  }, [client, hydrate, readParts]);
  /** Takes a tab back to dormant: no attachment, nothing hydrated, nothing in flight for it. Its name stays in the strip. */
  const park = useCallback((id: string) => {
    opened.current.delete(id); wanted.current.delete(id); startupChoices.current.delete(id); epochs.current.set(id, (epochs.current.get(id) ?? 0) + 1);
    mutate(id, parkController);
  }, [mutate]);
  const drainRecovery = useCallback(async (guard: TabEffectGuard) => {
    while (wanted.current.size) {
      const [id, parts] = wanted.current.entries().next().value!;
      wanted.current.delete(id); await readParts(id, parts, guard); guard.check();
    }
  }, [readParts]);
  const finishRecovery = useCallback(() => { managedBusy.current = false; }, []);
  return { finishRecovery, prepareRecovery, hydrateGuarded, drainRecovery, park, controllers, current, write, mutate, ingest, hydrate, poll, loadOlderHistory, watchReader, readFrames, request };
}
export type ConversationJournal = ReturnType<typeof useConversationJournal>;
