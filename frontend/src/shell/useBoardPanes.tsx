import { useCallback, useEffect, useRef } from 'react';
import type { useConversationControllers } from './useConversationControllers';
import type { StageTab } from './Stage';
import type { BoardPaneContextValue } from './boardPaneContext';
import { useBoardPaneState, type BoardPaneReport } from './useBoardPaneState';
import { useBoardPaneDrag } from './useBoardPaneDrag';
import { BoardPaneConversation, type BoardPaneConversationProps } from './BoardPaneConversation';
import { olderTranscriptHistory } from './TranscriptOlderHistory';
import { waitingReplyFor } from './conversationWaitingReply';
import { AUTO_LABEL } from './useAutoRouteOptions';
import { AUTO_POOL_ID } from '../bridge/routeModelChoiceClient';
import type { RouteModelChoice } from './routeModelChoice';
import type { ComposerModelOption } from './useComposerModelOptions';
import { typedErrorOf } from './transcriptModel';

type Host = ReturnType<typeof useConversationControllers>;

export interface UseBoardPanesOptions {
  readonly host: Host;
  /** The narrow shell has no chat tab strip; Chat is a stage tab there, so nothing is offered. */
  readonly compact: boolean;
  readonly stageTab: StageTab;
  readonly openStage: (tab: StageTab) => void;
  readonly announce: (level: 'polite' | 'assertive', text: string) => void;
  readonly renderToolCall: BoardPaneConversationProps['renderToolCall'];
  readonly openLink?: (url: string) => void;
  /** Chat's model list, for the names of pools and of the model a reply is awaited from. */
  readonly modelOptions: readonly ComposerModelOption[];
}

/** The model the next message goes to, in the words Chat's model chip uses. */
const modelLabel = (choice: RouteModelChoice | null, options: readonly ComposerModelOption[]): string => choice === null ? 'No model chosen'
  : choice.pool_id === AUTO_POOL_ID ? AUTO_LABEL
    : choice.pool_id ? ['Pool', options.find((option) => option.routeModel?.pool_id === choice.pool_id)?.label].filter(Boolean).join(' · ') : choice.vendor_model_id;

/**
 * Lets an open conversation be shown in a Board pane, by dragging its chat
 * tab onto the pane or from the tab's menu. The pane reads the same
 * conversation state Chat reads and sends through the same inbox, so the
 * transcript, the draft and the queue are one thing seen in two places.
 */
export function useBoardPanes({ host, compact, stageTab, openStage, announce, renderToolCall, openLink, modelOptions }: UseBoardPanesOptions) {
  const hostRef = useRef(host); hostRef.current = host;
  const titleOf = useCallback((id: string) => hostRef.current.tabs.find((tab) => tab.id === id)?.title
    ?? hostRef.current.conversations[id]?.title ?? 'Conversation', []);
  const report = useCallback((item: BoardPaneReport) => {
    void hostRef.current.client.uiEvent({ level: item.level, event: item.event, surface: 'board', fields: item.fields,
      ...(item.conversationId === undefined ? {} : { conversation_id: item.conversationId }), ...(item.cause === undefined ? {} : { cause: item.cause }) })
      .catch(() => undefined);
  }, []);
  const state = useBoardPaneState({ enabled: !compact, openIds: host.tabsSettled ? host.tabOrder : null, titleOf, report,
    announce: (text) => announce('polite', text), reveal: () => { if (stageTab !== 'board') openStage('board'); } });
  // A conversation shown in a pane is opened: restore only opens the active tab, so a pane's tab is loaded here, once.
  const paneOpened = useRef(new Set<string>());
  useEffect(() => {
    if (!host.tabsSettled) return;
    for (const id of Object.values(state.placements)) {
      const item = host.conversations[id];
      if (item?.attachment != null && item.hydrated) { paneOpened.current.delete(id); continue; }
      if (paneOpened.current.has(id) || !host.tabOrder.includes(id)) continue;
      paneOpened.current.add(id);
      hostRef.current.loadBrowserConversation(id).catch((error: unknown) => console.warn('board.pane.open_failed', id,
        typedErrorOf(error)?.code ?? 'unavailable', 'effect: the pane says the conversation could not be opened'));
    }
  }, [host.tabsSettled, host.tabOrder, host.conversations, state.placements]);
  const drag = useBoardPaneDrag({ enabled: !compact, elements: state.elements, place: state.place, titleOf, report });

  const renderConversation = (id: string, giveBack: () => void) => {
    const conversation = host.conversations[id];
    const open = conversation !== undefined && conversation.attachment !== null && conversation.hydrated;
    const historyRepair = conversation?.history?.olderFailure === 'refresh';
    const note = open || historyRepair ? null : host.tabsSettled && conversation?.attachment == null ? 'This conversation could not be opened.' : 'Opening the conversation…';
    const route = conversation?.selectedRouteModel ?? null;
    const inbox = { ...host.inbox, chips: host.inbox.chips(id).filter((chip) => chip.item.state !== 'removed'), busy: host.inbox.busy(conversation), stopNote: host.inbox.stopNotes[id],
      interrupt: () => host.inbox.interrupt(id), escape: () => host.inbox.escape(id) };
    const send = (text: string, interrupt: boolean) => {
      if (text.trim() === '/new' && (conversation?.images.length ?? 0) === 0) {
        // The conversation-start command, as in Chat: it opens a new conversation on this pane's model and is never sent as a message.
        host.setDraftFor(id, '');
        void host.create(undefined, id).then(() => announce('polite', 'New conversation'), (error: unknown) => announce('assertive', typedErrorOf(error)?.message ?? 'A new conversation could not be started.'));
        return true;
      }
      // The admission result goes back to the composer: null is a refusal and keeps the draft, as in Chat.
      return host.send(text, interrupt, undefined, id);
    };
    return <BoardPaneConversation key={id} inbox={inbox} noHost={host.hostState === 'no-host'} starting={host.ready?.chat_only === true} renderToolCall={renderToolCall} onOpenLink={openLink}
      view={{ id, title: titleOf(id), note, messages: conversation?.messages ?? [], draft: host.draftStore(id).getSnapshot(), draftStore: host.draftStore(id), images: conversation?.images ?? [],
        modelLabel: modelLabel(route, modelOptions), selectedRouteModel: route, agentId: conversation?.coordinate.standing_agent_id ?? 'agent:prime:main',
        waitingReply: open ? waitingReplyFor(conversation, conversation.operations, modelOptions) : null,
        modelChoicePending: conversation !== undefined && !conversation.modelChoiceInitialized,
        olderHistory: olderTranscriptHistory(open || historyRepair ? conversation?.history ?? null : null,
          (signal) => host.journal.loadOlderHistory(id, signal), () => host.refreshHistory(id), (scrolledUp) => host.journal.watchReader(id, scrolledUp)) }}
      onSend={send} onDraft={(text) => host.setDraftFor(id, text)} onRemoveImage={host.removeImage} onGiveBack={giveBack}
      onStop={() => { void host.inbox.stop(id); }} />;
  };

  const context: BoardPaneContextValue = { enabled: !compact, placements: state.placements, panes: state.panes, register: state.register, drag: drag.store,
    place: state.place, giveBack: state.giveBack, beginTabDrag: drag.begin, renderConversation };
  return { context, store: drag.store };
}
