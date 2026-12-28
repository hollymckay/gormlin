import { sameAttachment } from './conversationControllerState';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { pageHostClient, type Accepted, type HostReady } from '../bridge/client';
import { subscribePushedRead } from '../bridge/stateTopic';
import type { ConversationCatalogEntry, StandingRoute } from '../bridge/generated/conversation.gen';
import type { StandingAgentDefinition } from '../bridge/configClient';
import type { BrowserViewState } from '../browser/browserControl';
import { useConversationJournal } from './useConversationJournal';
import { useConversationDraftStore } from './useConversationDraftStore';
import { useConversationMessaging } from './useConversationMessaging';
import { typedErrorOf } from './transcriptModel';
import { useComposerImages } from './useComposerImages';
import { useChatModelCatalog } from './useChatModelCatalog';
import { selectAgentRoute } from './agentRouteSelection';
import type { BrowserAnswerPrimePreparation } from '../bridge/generated/browserAnswerPrime.gen';
import { useGlobalWorkObservation } from './useGlobalWorkObservation';
import { applyAcknowledgedTarget, applyPresentationUpdates } from './conversationPresentation';
import { useConversationModelChoiceMutations } from './useConversationModelChoiceMutations';
import { useConversationRename } from './useConversationRename';
import { useConversationArchive } from './useConversationArchive';
import { activeReadyFor, tabsFor } from './conversationViewProjection';
import { useConversationWindowTabs } from './useConversationWindowTabs';
import { createRecoveryAttach } from './viewerResume';
import { useBackgroundTabSignals } from './useBackgroundTabSignals';
import type { TranscriptBranchRequest } from './TranscriptMessageActions';
import { branchNoticeText } from './branchNotice';
import { branchTitle } from './branchEmptyMessage';
import { useHostConnection, type HostViewRecovery } from './useHostConnection';
import { isFullReadyUpgrade } from './desktopHostReady';
import type { RecoveryContext } from '../bridge/reconnectController';
export type { ConversationController } from './conversationControllerState';
export interface UseConversationControllersOptions { readonly managedRecovery?: boolean; readonly recoveryViews?: HostViewRecovery; readonly announce?: (level: 'polite' | 'assertive', text: string, clearIfCurrent?: string) => void; readonly browser?: BrowserViewState; }
export function useConversationControllers(options: UseConversationControllersOptions = {}) {
  const announceRef = useRef(options.announce); announceRef.current = options.announce;
  const announceTabs = useCallback((text: string) => announceRef.current?.('assertive', text), []);
  const client = useMemo(() => pageHostClient(), []);
  const [ready, setReady] = useState<HostReady | null>(null);
  const readyRef = useRef<HostReady | null>(null);
  const managedRecovery = useRef(options.managedRecovery === true).current;
  if (managedRecovery !== (options.managedRecovery === true)) throw new Error('Recovery mode must remain stable.');
  // A render started before the desktop upgrade cannot reset the ref to chat-only.
  if (!managedRecovery && !isFullReadyUpgrade(ready, readyRef.current)) readyRef.current = ready;
  const modelCatalog = useChatModelCatalog(client, ready, setReady);
  const [route, setRoute] = useState<StandingRoute | null>(null);
  const [catalog, setCatalog] = useState<readonly ConversationCatalogEntry[]>([]);
  const refreshGeneration = useRef(0);
  const recoveryContext = useRef<RecoveryContext>();
  const preferenceTail = useRef<Promise<void>>(Promise.resolve());
  const refreshRef = useRef<() => Promise<ConversationCatalogEntry[]>>(async () => []);
  const onCommittedHeadAdvanced = useCallback((conversationId: string, _headId: string, _generation: number) => {
    if (recoveryContext.current !== undefined) return; // The recovery in progress reads the list itself.
    void refreshRef.current().catch((error) =>
      console.warn('conversation.catalog.refresh.failed', typedErrorOf(error)?.code ?? 'unavailable', conversationId, 'effect: conversation list may be stale'));
  }, []);
  const journal = useConversationJournal(client, onCommittedHeadAdvanced, managedRecovery);
  const { controllers, current, write, mutate: journalMutate, hydrate } = journal; const { mutate, setDraft: setDraftFor, storeFor: draftStore, notify: notifyDraft } = useConversationDraftStore(current, journalMutate);
  const draftAwareJournal = useMemo(() => ({ ...journal, mutate }), [journal, mutate]);
  const globalCounts = useGlobalWorkObservation(client, ready, controllers, write);
  const refresh = useCallback(async (context?: RecoveryContext) => {
    context ??= recoveryContext.current;
    const capturedReady = readyRef.current;
    const generation = ++refreshGeneration.current;
    const rows: ConversationCatalogEntry[] = []; let cursor: string | undefined;
    do {
      const page = await client.conversationCatalog({ limit: 100, cursor });
      if (managedRecovery && capturedReady !== readyRef.current) throw new Error('Catalog connection changed.');
      if (context && (context.signal.aborted || !context.isCurrent())) throw new Error('Catalog recovery expired.');
      rows.push(...page.conversations); cursor = page.next_cursor ?? undefined;
      if (cursor === undefined) {
        if (generation !== refreshGeneration.current) { if (context) throw new Error('Catalog read superseded.'); return []; }
        setCatalog(rows); setRoute(page.standing_route);
        write((items) => Object.fromEntries(Object.entries(items).map(([id, item]) => {
          const row = rows.find((entry) => entry.conversation_id === id);
          return [id, row === undefined ? item : { ...item, title: row.title || `Conversation ${id.slice(0, 8)}` }];
        })));
      }
    } while (cursor !== undefined);
    return rows;
  }, [client, write]);
  refreshRef.current = refresh;
  // The host pushes conversation.catalog after every change to the list (a rename or archive from the phone or another
  // window, a conversation the host made: rollover successor, work, Discord). A recovery in progress refreshes the list itself;
  // outside one, a browser view follows the push like the app window.
  useEffect(() => {
    return subscribePushedRead(client, 'conversation.catalog', async () => {
      if (readyRef.current === null || recoveryContext.current !== undefined) return;
      await refreshRef.current().catch((error) => {
        console.warn('conversation.catalog.refresh.failed', typedErrorOf(error)?.code ?? 'unavailable', 'pushed', 'effect: conversation list may be stale');
        throw error;
      });
    }, { minGapMs: 500 });
  }, [client]);
  const recoveryAttach = useMemo(() => managedRecovery ? createRecoveryAttach({ client, hydrate: journal.hydrate, readFrames: journal.readFrames,
    defer: journal.request }) : undefined, [client, managedRecovery, journal.hydrate, journal.readFrames, journal.request]);
  const tabs = useConversationWindowTabs({ client, readyRef, setReady, current, write, mutate, hydrate,
    refresh, announce: announceTabs, managedRecovery, hydrateGuarded: managedRecovery ? journal.hydrateGuarded : undefined, park: journal.park, recoveryAttach });
  const { captureTabGuard } = tabs;
  const connection = useHostConnection({ client, views: options.recoveryViews,
    installReady: value => { readyRef.current = value; setReady(value); },
    finishRecovery: () => { recoveryContext.current = undefined; journal.finishRecovery(); },
    prepareRecovery: context => { recoveryContext.current = context; journal.prepareRecovery(context); }, recoverTabs: tabs.recoverTabs, finishTabs: tabs.finishTabs, refreshCatalog: refresh,
    drainJournal: () => journal.drainRecovery(tabs.captureTabGuard()) });
  const { activeId, activeID, select } = tabs;
  useBackgroundTabSignals(client, controllers, activeId, mutate, options.announce);
  const rename = useConversationRename(client, refresh);
  const transitioning = useRef(new Set<string>());
  const onAcceptedInput = useCallback(() => {
    void refreshRef.current().catch((error) =>
      console.warn('conversation.catalog.refresh.failed', typedErrorOf(error)?.code ?? 'unavailable', 'effect: conversation list may be stale'));
  }, []);
  const { operations, inbox, permissionTier, defaultPermissionTier } = useConversationMessaging(client, draftAwareJournal, activeID, ready, globalCounts.turns, options.announce, undefined, onAcceptedInput);
  const beginLeave = useCallback((id: string) => {
    // A second archive or delete of the same conversation goes to the host too; it applies after the first.
    // Archive keeps the conversation, so it is never refused for local unsent work; only delete asks (below).
    if (transitioning.current.has(id)) return () => undefined;
    transitioning.current.add(id);
    return () => { transitioning.current.delete(id); };
  }, [current, inbox]);
  const archiveBase = useConversationArchive(client, refresh, tabs.forgetTab, useCallback((id: string) => current.current[id] !== undefined, [current]), beginLeave);
  // Delete loses an unsent draft, attachment or queued message for good. The row's own inline
  // "Delete for good?" prompt names it (ConversationRowActions), so there is one question, not a
  // second dialog on top of it.
  const archive = useMemo(() => ({ ...archiveBase, unsent: (id: string) => {
    const controller = current.current[id];
    return controller?.draft ? 'an unsent draft' : controller?.images.length ? 'an unsent attachment' : inbox.hasLocal(id) ? 'an unsent queued message' : '';
  } }), [archiveBase, current, inbox]);
  const images = useComposerImages(client, journal, activeID, ready, options.browser ?? {
    attached: false, target_id: null, generation: null, loading: false, can_go_back: false, can_go_forward: false,
    observation: null, navigation: null, input_owner: { revision: 0, state: 'unavailable', auto_acquire: false, owner: null, previous_owner: null, resumable: false, expires_at: null, cause: '', effect_unobserved: false, latch_durability: 'unknown', latch_durability_revision: 0 },
    tabs: [], active_tab_id: '', history: [], history_status: null, history_error: '', bookmarks: [], answers: [],
  }, options.announce);
  const openMutation = tabs.openMutation;
  // New, Promote, Duplicate, Branch and pin/mute name only their target (New also the chat the operator was in, whose agent
  // and model the new chat takes); the host applies each as it is now, never waiting on this window's route, head or attachment snapshot.
  const create = useCallback(async (title?: string, from = activeID.current): Promise<string | undefined> => {
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationNew({ ...(title === undefined ? {} : { title }), ...(from ? { from_conversation_id: from } : {}) });
    guard.check(); setRoute(mutation.standing_route); await openMutation(mutation, title ?? 'New conversation', true, guard); await refresh();
    return mutation.conversation.conversation_id;
  }, [activeID, captureTabGuard, client, openMutation, refresh]);
  // The model picker's callback is memoized; it reaches the current create through this ref, not a stale one.
  const createRef = useRef(create); createRef.current = create;
  const createForAgent = useCallback(async (definition: StandingAgentDefinition, commandId?: string) => {
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.agentConversationNew({ standing_agent_id: definition.standing_agent_id,
      command_id: commandId });
    await openMutation(mutation, definition.display_name, true, guard);
    await refresh();
  }, [captureTabGuard, client, openMutation, refresh]);
  const resume = useCallback(async (id: string, activate?: () => boolean) => {
    const origin = activeID.current;
    const originAttachment = origin === null ? null : current.current[origin]?.attachment ?? null;
    const mayActivate = activate === undefined ? true : () => activeID.current === origin
      && origin !== null && sameAttachment(current.current[origin]?.attachment ?? null, originAttachment) && activate();
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationResume({ conversation_id: id });
    await openMutation(mutation, catalog.find((row) => row.conversation_id === id)?.title || 'Conversation', mayActivate, guard);
    try {
      await refresh();
    } catch (error) {
      console.warn('conversation.catalog.refresh.failed', typedErrorOf(error)?.code ?? 'unavailable', 'effect: conversation list may be stale');
      announceRef.current?.('assertive', 'The conversation opened, but the saved conversation list could not be refreshed.');
    }
  }, [captureTabGuard, activeID, catalog, client, current, openMutation, refresh]);
  const promote = useCallback(async (id = activeID.current ?? '') => {
    const coordinate = current.current[id]?.coordinate ?? catalog.find((row) => row.conversation_id === id);
    if (coordinate === undefined) return;
    if (coordinate.standing_agent_id !== 'agent:prime:main') {
      const guard = captureTabGuard(); guard.check();
      await selectAgentRoute(client, coordinate); guard.check();
      await refresh();
      return;
    }
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationPromote({ conversation_id: coordinate.conversation_id });
    guard.check(); setRoute(mutation.standing_route); await refresh();
  }, [captureTabGuard, catalog, client, current, refresh]);
  const duplicate = useCallback(async (id: string) => {
    const source = current.current[id];
    if (source === undefined) return;
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationDuplicate({ conversation_id: source.coordinate.conversation_id,
      title: branchTitle(source.title) });
    await openMutation(mutation, mutation.conversation.conversation_id === id ? source.title : branchTitle(source.title), true, guard);
    await refresh();
  }, [captureTabGuard, client, current, openMutation, refresh]);
  const branch = useCallback(async (id: string, request: TranscriptBranchRequest) => {
    const source = current.current[id];
    if (source === undefined) return;
    const { throughGeneration, draft, omitted } = request;
    const title = `Branch of ${source.title.replace(/ · Main$/, '')}`;
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationBranch({ conversation_id: source.coordinate.conversation_id,
      through_generation: throughGeneration, title, omitted_parts: omitted ? omitted.images + omitted.other : 0 });
    await openMutation(mutation, title, true, guard); guard.check();
    // The receipt's notice stays in the new tab until dismissed. Edit and
    // resend: the old text waits in the composer; nothing is sent until the
    // operator sends it.
    const branchNotice = branchNoticeText(title, throughGeneration, mutation.branch, omitted, draft !== undefined);
    mutate(mutation.conversation.conversation_id, (item) => ({ ...item, branchNotice, ...(draft === undefined || item.draft !== '' ? {} : { draft }) }));
    announceRef.current?.('polite', branchNotice);
    await refresh();
  }, [captureTabGuard, client, current, mutate, openMutation, refresh]);
  const dismissBranchNotice = useCallback(() => { if (activeID.current !== null) mutate(activeID.current, (item) => ({ ...item, branchNotice: null })); }, [mutate]);
  const setTabPreference = useCallback(async (id: string, field: 'muted', desired?: boolean) => {
    const prior = preferenceTail.current;
    const run = prior.catch(() => undefined).then(async () => {
      const source = current.current[id];
      if (source === undefined) return;
      const value = desired ?? !source[field];
      const mutation = await client.conversationTabPreference({ conversation_id: source.coordinate.conversation_id, [field]: value });
      if (!Number.isSafeInteger(mutation.presentation_revision) || (mutation.presentation_revision ?? 0) <= 0 || typeof mutation.muted !== 'boolean' || mutation.muted !== value
        || mutation.conversation.conversation_id !== id) throw new Error('The mute change was not confirmed.');
      write((items) => {
        const next = applyPresentationUpdates(items, mutation.presentation_updates);
        const target = next[id];
        return target === undefined ? next : { ...next, [id]: applyAcknowledgedTarget(target, mutation) };
      });
    });
    preferenceTail.current = run.catch(() => undefined);
    await run;
  }, [captureTabGuard, client, current, mutate, write]);
  const boxChanged = useRef(inbox.boxChanged); boxChanged.current = inbox.boxChanged;
  const typeInto = useCallback((id: string, draft: string) => { setDraftFor(id, draft); boxChanged.current(id); }, [setDraftFor]);
  const removeImage = useCallback((image: Parameters<typeof images.remove>[0]) => { images.remove(image); boxChanged.current(image.capture.controllerId); }, [images.remove]);
  const setDraft = useCallback((draft: string) => { const id = activeID.current; if (id !== null) typeInto(id, draft); }, [activeID, typeInto]);
  const appendDraft = useCallback((text: string): boolean => {
    const id = activeID.current;
    if (id === null || !current.current[id]) return false;
    mutate(id, (item) => ({ ...item, draft: [item.draft, text].filter(Boolean).join('\n') }));
    return true;
  }, [activeID, current, mutate]);
  const { selectRouteModel, setConversationEffort, setConversationWindow } = useConversationModelChoiceMutations(client, current, activeID, mutate, announceRef, () => createRef.current());
  const reopenTranscript = useCallback(async (id: string) => {
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationResume({ conversation_id: id });
    await openMutation(mutation, current.current[id]?.title || 'Conversation', false, guard);
  }, [captureTabGuard, client, current, openMutation]);
  const refreshTranscript = useCallback(async (requestedID?: string) => {
    const id = requestedID ?? activeID.current;
    if (id != null) await reopenTranscript(id);
    await refresh();
  }, [activeID, reopenTranscript, refresh]);
  const refreshHistory = useCallback(async (id: string) => {
    await reopenTranscript(id);
    const item = current.current[id];
    if (!item?.hydrated || !item.history || item.history.olderFailure === 'refresh') {
      throw new Error('Saved history could not be refreshed.');
    }
  }, [current, reopenTranscript]);
  const active = activeId === null ? null : current.current[activeId] ?? controllers[activeId] ?? null;
  const bindings = ready?.bindings ?? [];
  const activeReady = useMemo(() => activeReadyFor(ready, active), [ready, active?.coordinate, active?.attachment]);
  const activeOperations = active?.operations ?? [];
  const workspaceTarget = useCallback((id: string) => {
    const item = current.current[id];
    return item?.attachment ? { title: item.title, attachment: item.attachment } : null;
  }, [current]);
  const loadBrowserConversation = useCallback(async (id: string) => {
    if (readyRef.current === null) throw new Error('Host is not ready to load this conversation.');
    const item = current.current[id];
    if (item?.attachment !== null && item?.attachment !== undefined) {
      if (managedRecovery) await journal.hydrateGuarded(id, captureTabGuard()); else await hydrate(id);
      return;
    }
    const row = catalog.find((candidate) => candidate.conversation_id === id);
    const guard = captureTabGuard(); guard.check();
    const mutation = await client.conversationResume({ conversation_id: id });
    if (mutation.attachment == null) throw new Error('Conversation resume returned no attachment.');
    await openMutation(mutation, row?.title || `Conversation ${id.slice(0, 8)}`, false, guard);
  }, [captureTabGuard, catalog, client, current, hydrate, openMutation]);
  const sendPreparedBrowserAnswer = useCallback(async (preparation: BrowserAnswerPrimePreparation): Promise<Accepted> => {
    const targetID = preparation.target.target.conversation_id;
    await loadBrowserConversation(targetID);
    return operations.sendBrowserAnswer(preparation);
  }, [loadBrowserConversation, operations.sendBrowserAnswer]);
  const counts = globalCounts.counts;
  return { refreshViews: connection.refreshViews, journal, client, ready, activeReady, bindings, catalog, route, workspaceTarget, ...modelCatalog,
    browserConversations: Object.values(controllers).map((item) => ({ conversationId: item.id,
      standingAgentId: item.coordinate.standing_agent_id, title: item.title, operations: item.operations,
      messages: item.messages, hydrated: item.hydrated })),
    loadBrowserConversation,
    tabs: tabsFor(controllers, catalog, tabs.tabOrder, activeId, tabs.openingIds), tabOrder: tabs.tabOrder, tabsSettled: tabs.settled, conversations: controllers,
    active, activeId, select, setDraft, setDraftFor: typeInto, draftStore, appendDraft, send: inbox.send, inbox, sendBrowserAsk: operations.sendBrowserAsk, sendPreparedBrowserAnswer,
    recoverableDrafts: Object.values(current.current).filter((item) => (item.id !== activeId || !item.attachment) && (item.draft || item.images.length > 0)),
    reconcileBrowserAnswerPrime: operations.reconcileBrowserAnswerPrime, cancel: operations.cancel,
    create, createForAgent, resume, promote, detach: tabs.closeTab, closeTab: tabs.closeTab,
    duplicate, branch, dismissBranchNotice, rename, archive, unavailableTabs: tabs.unavailableTabs, windowStateError: tabs.stateError,
    retryWindowState: tabs.retryRestore, retrySavedTab: tabs.retrySavedTab,
    mute: (id = activeID.current ?? '') => setTabPreference(id, 'muted'), refresh, hostState: client.hostState(),
    conversationCount: catalog.length || Object.keys(controllers).length,
    modelLabel: active?.selectedRouteModel?.vendor_model_id ?? (client.hostState() === 'no-host' ? 'No host' : 'Choose model'),
    messages: active?.messages ?? [], images: active?.images ?? [], imageImportAvailable: ready?.image_import_available === true,
    captureImageChooser: images.captureChooser, addImageFiles: images.addFiles, removeImage, retryImage: images.retry,
    selectedRouteModel: active?.selectedRouteModel ?? null, permissionTier, defaultPermissionTier,
    modelChoiceSource: active?.modelChoiceSource ?? 'none', modelChoiceEffort: active?.modelChoiceEffort ?? '',
    modelChoiceEffortOverride: active?.modelChoiceEffortOverride ?? '',
    modelChoiceEffortSource: active?.modelChoiceEffortSource ?? 'admin',
    modelChoiceInheritedEffort: active?.modelChoiceInheritedEffort ?? '',
    modelChoiceInheritedSource: active?.modelChoiceInheritedSource ?? 'admin',
    modelChoiceRevision: active?.modelChoiceRevision ?? 0, modelChoiceWindow: active?.modelChoiceWindow ?? '', selectRouteModel, setConversationEffort, setConversationWindow,
    operations: activeOperations, counts, refreshTranscript, refreshHistory };
}
