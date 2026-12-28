import { memo, useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';
import type { ToolResultBlock } from './transcriptModel';
import './Transcript.css';
import { VerifiedImageView } from './VerifiedImageView';
import { TranscriptFileChip } from './TranscriptFileChip';
import { GeneratedImageView } from './GeneratedImageView';
import type { GeneratedImageInfo } from './generatedImage';
import { ChildResultCard, type ChildResultOpenRequest } from './ChildResultInput';
import { AppliedAgentInstructions, type AppliedAgentDefinition } from './AppliedAgentInstructions';
import { DiscordMark } from './DiscordMark';
import { onMessageNavKeyDown } from './transcriptMessageNav';
import { TranscriptMarkdown } from './TranscriptMarkdown';
import { TranscriptOperatorText, isOperatorTyped } from './TranscriptPlainText';
import { ThinkingDisclosure } from './ThinkingDisclosure';
import { compactStoppedMessages, isJobNotice } from './transcriptPresentation';
import { JobNoticeRow } from './JobNoticeRow';
import { TranscriptOutcomeLabel } from './TranscriptOutcomeLabel';
import { PendingInboxStatuses, type InboxComposerControl } from './PendingInbox';
import type { TurnRoute } from '../bridge/generated/turnRoute.gen';
import { TurnRouteLabel, firstAssistantPerOperation } from './TurnRouteLabel';
import { GeneratedImageAccountLabels } from './generatedImageAccount';
import { TranscriptMessageActions, type TranscriptBranchRequest } from './TranscriptMessageActions';
import { TranscriptWaitingRow } from './TranscriptWaitingRow';
import type { WaitingReply } from './conversationWaitingReply';
import { markdownText, transcriptSendAgainSource } from './transcriptSendAgainSource';
import { TranscriptHandoffCard, isRolloverHandoff } from './TranscriptHandoffCard';
import { MessageTime, TurnDuration, onlyTimedToolRows } from './TranscriptTimes';
import { TranscriptWindow } from './TranscriptWindow';
import { rowStateChild, rowStatePath, TranscriptRowStateProvider } from './TranscriptRowState';
import { flushPendingImageFailures } from './imagePresentationReceipt';
/* The caller supplies opaque tool-call markup; transcript layout owns its containing message row. */
export type TranscriptRole = 'user' | 'assistant';
export type TranscriptProvenanceKind = 'human' | 'heartbeat' | 'automated';
export interface TranscriptProvenance {
  readonly kind: TranscriptProvenanceKind;
  /** The channel an operator input arrived on; 'discord' for the Discord DM bridge. */
  readonly transport?: string;
  readonly producer_kind?: string;
  readonly producer_resource_id?: string;
  readonly work_origin_id?: string;
  readonly standing_agent_id?: string;
  readonly conversation_id?: string;
}
/** Host chronology; timestamps may be displayed, never used as ordering keys. */
export interface TranscriptChronology {
  readonly groupId: string;
  /** When the turn was accepted. A row's own start is rowAt. */
  readonly createdAt: string;
  /** When this row itself began (the frame that made it); absent for rows restored from a saved transcript. */
  readonly rowAt?: string;
  /** When the turn's terminal frame arrived; absent while it runs or when the turn was restored from a saved transcript. */
  readonly endedAt?: string;
  /** The host still has this turn in flight. */
  readonly running?: boolean;
  readonly generation?: number;
  readonly sequence?: number;
  readonly source: 'baseline' | 'retained';
  readonly hostMessageId?: string;
  readonly operationId?: string;
  readonly provenance?: TranscriptProvenance;
  readonly agentDefinition?: AppliedAgentDefinition;
}
export interface TranscriptTextSegment {
  readonly kind: 'text';
  readonly id: string;
  readonly text: string;
  readonly providerItemId?: string;
  readonly providerPhase?: 'commentary' | 'partial_answer' | 'final_answer';
}

export interface TranscriptThinkingSegment { readonly kind: 'thinking'; readonly id: string; readonly text: string; }
/** An attached image, or (with generated) one a model produced; a generated
 * failure has an empty uri and names why. */
export interface TranscriptImageSegment { readonly kind: 'image'; readonly id: string; readonly block: Extract<ToolResultBlock, { kind: 'image' }>; readonly generated?: GeneratedImageInfo; }
/** A file the operator attached (text file or PDF): shown by name, type and size. */
/** The document variant of a result block (the union shares one variant with audio and resource). */
export type ToolResultFileBlock = Extract<ToolResultBlock, { kind: 'audio' | 'document' | 'resource' }>;
export interface TranscriptFileSegment { readonly kind: 'file'; readonly id: string; readonly block: ToolResultFileBlock; }
export interface TranscriptInboxSegment {
  readonly kind: 'inbox'; readonly id: string; readonly itemIDs: readonly string[];
  readonly origin: string; readonly sourceRef?: string; readonly editedBy?: string; readonly transport?: string; readonly text: string;
  /** The host's child-result declaration, when it made one; never inferred from text. */
  readonly childResult?: unknown;
  readonly images: readonly Extract<ToolResultBlock, { kind: 'image' }>[];
  readonly files?: readonly ToolResultFileBlock[];
  readonly deliveryState?: string;
  /** A finished job's own message as the host sent it. JobNoticeRow draws it in words; it is never shown as text. */
  readonly jobResult?: string;
}

export interface TranscriptToolCallSegment<TToolCall = unknown> {
  readonly kind: 'tool-call';
  readonly id: string;
  readonly toolCall: TToolCall;
}

export type TranscriptSegment<TToolCall = unknown> =
  | TranscriptTextSegment
  | TranscriptThinkingSegment
  | TranscriptImageSegment
  | TranscriptFileSegment
  | TranscriptInboxSegment
  | TranscriptInputItemSegment<TToolCall>
  | TranscriptToolCallSegment<TToolCall>;

export interface TranscriptInputItemSegment<TToolCall = unknown> {
  readonly kind: 'input-item'; readonly id: string; readonly itemID: string; readonly agentSenderName?: string;
  readonly origin: string; readonly sourceRef?: string; readonly editedBy?: string; readonly transport?: string;
  readonly childResult?: unknown;
  /** As on TranscriptInboxSegment. */
  readonly jobResult?: string;
  readonly segments: readonly TranscriptSegment<TToolCall>[];
}

export interface TranscriptToolCallContext {
  readonly rowStateKey?: string;
  readonly operationId?: string;
  readonly sourceMessageId?: string;
  readonly sourceText?: string;
  readonly sourceContentBlocks?: readonly Record<string, unknown>[];
  readonly conversationId?: string;
}

export interface TranscriptMessage<TToolCall = unknown> {
  readonly inboxItemIDs?: readonly string[];
  readonly accumulatedInput?: boolean;
  readonly id: string;
  readonly role: TranscriptRole;
  readonly failed?: boolean;
  readonly segments: ReadonlyArray<TranscriptSegment<TToolCall>>;
  readonly chronology?: TranscriptChronology;
}

export interface TranscriptProps<TToolCall = unknown> {
  readonly assistantLabel?: string;
  readonly live?: boolean;
  readonly messages: ReadonlyArray<TranscriptMessage<TToolCall>>;
  /** Slot: renders one tool-call row from its opaque payload. */
  readonly renderToolCall: (segment: TranscriptToolCallSegment<TToolCall>, context?: TranscriptToolCallContext) => ReactNode;
  readonly parentConversationId?: string;
  readonly onOpenChildResult?: (request: ChildResultOpenRequest) => void;
  readonly onOpenLink?: (url: string) => void;
  readonly localNotices?: ReactNode;
  readonly emptyMessage?: ReactNode;
  readonly thinkingDefaultOpen?: boolean;
  readonly pendingInbox?: InboxComposerControl;
  /** Which account/payer and model answered each turn, keyed by operation id (useTurnRoutes). */
  readonly turnRoutes?: ReadonlyMap<string, TurnRoute>;
  /** Branch from a saved answer, or edit and resend a saved message, into a new conversation. */
  readonly onBranch?: (request: TranscriptBranchRequest) => void;
  readonly waitingReply?: WaitingReply | null;
  readonly onOpenPolicyPark?: (parkId: string) => void;
}

const ROLE_LABEL: Record<TranscriptRole, string> = {
  user: 'You',
  assistant: 'Gormlin',
};

// One operator runs this Gormlin. Heartbeat and automated work stamp their
// provenance; every other input is the operator's.
function inputLabel(provenance: TranscriptProvenance | undefined, accumulated = false): string {
  if (accumulated) return 'Accumulated input';
  switch (provenance?.kind) {
    case 'heartbeat': return 'Heartbeat';
    case 'automated': return 'Automated work';
    default: return 'You';
  }
}

function TranscriptSegmentView<TToolCall>({ segment, renderToolCall, parentConversationId, parentMessageId, toolCallContext, onOpenChildResult, onOpenLink, thinkingDefaultOpen, thinkingStateVersion, failed, plain, rowStateKey }: {
  segment: TranscriptSegment<TToolCall>;
  renderToolCall: TranscriptProps<TToolCall>['renderToolCall'];
  thinkingDefaultOpen: boolean;
  thinkingStateVersion: number;
  failed?: boolean; plain?: boolean;
  /** Row-state path of the parent: the message, or the input item holding this segment. */
  rowStateKey: string;
  parentConversationId?: string;
  parentMessageId?: string;
  toolCallContext?: TranscriptToolCallContext;
  onOpenChildResult?: (request: ChildResultOpenRequest) => void;
  onOpenLink?: (url: string) => void;
}) {
  // Every stored value of this segment is keyed under (parent path, segment id): two segments never share state.
  const selfKey = rowStateChild(rowStateKey, segment.id);
  if (segment.kind === 'input-item' && segment.jobResult !== undefined) return <JobNoticeRow content={segment.jobResult} itemID={segment.itemID} rowStateKey={selfKey} />;

  if (segment.kind === 'input-item') {
    const source = segment.agentSenderName ? `Message from ${segment.agentSenderName}`
      : segment.origin === 'dag_hold' ? 'Jobs notice' : segment.origin === 'operator' ? inputLabel({ kind: 'human' })
      : segment.origin === 'agent' ? 'Worker result' : segment.origin === 'job' ? 'Job result' : 'Automated input';
    const label = `${source}${segment.editedBy ? ' · edited by you' : ''}`;
    return <section className="gormlinTranscript__inputItem" data-agent-message={segment.agentSenderName ? 'true' : undefined} data-dag-hold={segment.origin === 'dag_hold' ? 'true' : undefined} aria-label={label} data-inbox-item={segment.itemID}
      data-context-menu-message-content=""
      data-context-menu-message-id={segment.itemID} data-context-menu-markdown={markdownText(segment.segments)} data-context-menu-failed={failed ? 'true' : 'false'}>
      <strong className="gormlinTranscript__roleLabel gormlinTranscript__inboxLabel">{label}{segment.transport === 'discord' && <DiscordMark />}</strong>
      {segment.childResult !== undefined ? <ChildResultCard declaration={segment.childResult} itemID={segment.itemID} content={markdownText(segment.segments)} rowStateKey={selfKey}
        onOpen={onOpenChildResult} parentConversationId={parentConversationId} parentMessageId={parentMessageId} onOpenLink={onOpenLink} />
        : segment.segments.map((part) => <TranscriptSegmentView key={part.id} segment={part} renderToolCall={renderToolCall}
        parentConversationId={parentConversationId} parentMessageId={parentMessageId} onOpenChildResult={onOpenChildResult}
        onOpenLink={onOpenLink} thinkingDefaultOpen={thinkingDefaultOpen} failed={failed}
        plain={segment.origin === 'operator' || segment.origin === 'dag_hold' || Boolean(segment.agentSenderName)} toolCallContext={toolCallContext} thinkingStateVersion={thinkingStateVersion} rowStateKey={selfKey} />)}
    </section>;
  }

  if (segment.kind === 'text') {
    return plain ? <TranscriptOperatorText text={segment.text} onOpenLink={onOpenLink} /> : <TranscriptMarkdown text={segment.text} onOpenLink={onOpenLink} />;
  }

  if (segment.kind === 'thinking') {
    return <ThinkingDisclosure text={segment.text} defaultOpen={thinkingDefaultOpen} rowStateKey={rowStateChild(selfKey, `default-${thinkingStateVersion}`)} />;
  }

  if (segment.kind === 'image') {
    if (segment.generated) return <GeneratedImageView block={segment.block} info={segment.generated} rowStateKey={selfKey} presentation={{ conversationId: parentConversationId, source: 'generated' }} />;
    return <div className="gormlinTranscript__image"><VerifiedImageView image={{ uri: segment.block.uri, mediaType: segment.block.mediaType, size: segment.block.size }} alt={segment.block.filename || 'Attached image'} rowStateKey={selfKey} /></div>;
  }

  if (segment.kind === 'file') return <TranscriptFileChip block={segment.block} />;

  if (segment.kind === 'inbox' && segment.jobResult !== undefined) return <>
    {segment.deliveryState !== 'delivered' && <strong className="gormlinTranscript__roleLabel gormlinTranscript__inboxLabel">Delivery unconfirmed</strong>}
    <JobNoticeRow content={segment.jobResult} itemID={segment.itemIDs[0] ?? segment.id} rowStateKey={selfKey} />
  </>;

  if (segment.kind === 'inbox') {
    return <aside className="gormlinTranscript__inbox" data-context-menu-message-id={segment.itemIDs[0] ?? segment.id}
      data-context-menu-message-content=""
      data-context-menu-markdown={segment.text} data-context-menu-failed={failed && segment.deliveryState === 'delivered' ? 'true' : 'false'} aria-label={segment.origin === 'operator'
      ? `Your message, ${segment.deliveryState === 'delivered' ? 'delivered while the reply was in progress' : 'delivery unconfirmed'}: ${segment.text}` : `${segment.origin === 'agent' ? 'Worker result' : segment.origin === 'job' ? 'Job result' : 'Automated input'}${segment.editedBy ? ' · edited by operator' : ''}`}>
      {segment.transport === 'discord' && <strong><DiscordMark /></strong>}
      {segment.deliveryState !== 'delivered' && <strong className="gormlinTranscript__roleLabel gormlinTranscript__inboxLabel">Delivery unconfirmed</strong>}
      {segment.origin !== 'operator' && <strong className="gormlinTranscript__roleLabel gormlinTranscript__inboxLabel">{segment.origin === 'agent' ? 'Worker result' : segment.origin === 'job' ? 'Job result' : 'Automated input'}{segment.editedBy ? ' · edited by you' : ''}</strong>}
      {segment.childResult !== undefined ? <ChildResultCard declaration={segment.childResult} itemID={segment.itemIDs[0] ?? segment.id} content={segment.text} rowStateKey={selfKey}
        onOpen={onOpenChildResult} parentConversationId={parentConversationId} parentMessageId={parentMessageId} onOpenLink={onOpenLink} />
        : segment.origin === 'operator' ? <TranscriptOperatorText text={segment.text} onOpenLink={onOpenLink} /> : <TranscriptMarkdown text={segment.text} onOpenLink={onOpenLink} />}
      {segment.images.map((image, index) => <VerifiedImageView key={image.uri} image={image} alt={image.filename || 'Attached image'} rowStateKey={rowStateChild(selfKey, `image:${index}:${image.uri}`)} />)}
      {(segment.files ?? []).map((file) => <TranscriptFileChip key={file.uri ?? file.filename} block={file} />)}
    </aside>;
  }

  return (
    <div className="gormlinTranscript__toolCall">
      {renderToolCall(segment, { ...toolCallContext, rowStateKey: selfKey })}
    </div>
  );
}

function TranscriptView<TToolCall = unknown>({ messages, renderToolCall, parentConversationId, onOpenChildResult, onOpenLink, localNotices, emptyMessage = 'No messages yet.', assistantLabel = ROLE_LABEL.assistant, live = true, thinkingDefaultOpen = true, pendingInbox, turnRoutes, onBranch, waitingReply, onOpenPolicyPark }: TranscriptProps<TToolCall>) {
  useEffect(() => () => flushPendingImageFailures(parentConversationId), [parentConversationId]);
  const presentation = compactStoppedMessages(messages);
  const thinkingDefaults = useRef({ value: thinkingDefaultOpen, revision: 0 });
  if (thinkingDefaults.current.value !== thinkingDefaultOpen) thinkingDefaults.current = { value: thinkingDefaultOpen, revision: thinkingDefaults.current.revision + 1 };
  const announcedWaits = useRef(new Set<string>());
  const [announcementID, setAnnouncementID] = useState('');
  useEffect(() => {
    if (waitingReply === null || waitingReply === undefined) { setAnnouncementID(''); return; }
    if (announcedWaits.current.has(waitingReply.operationId)) return;
    announcedWaits.current.add(waitingReply.operationId);
    setAnnouncementID(waitingReply.operationId);
  }, [waitingReply?.operationId]);
  const announceWaiting = waitingReply !== null && waitingReply !== undefined && announcementID === waitingReply.operationId;
  const firstOfTurn = firstAssistantPerOperation(presentation.messages);
  const labeled = turnRoutes && turnRoutes.size > 0 ? firstOfTurn : undefined;
  const agentLabel = assistantLabel.startsWith('agent:') ? assistantLabel.split(':')[1] || assistantLabel : assistantLabel;
  const accumulated = (message: TranscriptMessage<TToolCall>) => message.accumulatedInput && !message.segments.every(isJobNotice);
  const renderMessage = (message: TranscriptMessage<TToolCall>) => (
    <article
      key={message.id}
      className="gormlinTranscript__message"
      data-role={message.role} data-msg-item="" data-transcript-row-id={message.id} tabIndex={-1}
      data-context-menu-message-id={message.chronology?.hostMessageId ?? message.id}
      data-context-menu-markdown={markdownText(message.segments)}
      data-context-menu-failed={message.failed ? 'true' : 'false'}
      aria-label={`${message.role === 'assistant' ? agentLabel : inputLabel(message.chronology?.provenance, accumulated(message))} message`}
    >
      <div className="gormlinTranscript__heading">
        {message.role === 'assistant' ? <>
          <AppliedAgentInstructions definition={message.chronology?.agentDefinition} label={agentLabel} />
          {!onlyTimedToolRows(message) && <MessageTime createdAt={message.chronology?.rowAt ?? message.chronology?.createdAt} />}
          {firstOfTurn.has(message.id) && <TurnDuration createdAt={message.chronology?.createdAt} endedAt={message.chronology?.endedAt} running={message.chronology?.running} />}
          {labeled?.has(message.id) && <TurnRouteLabel route={turnRoutes?.get(message.chronology?.operationId ?? '')} />}
        </> : <span className="gormlinTranscript__humanHeading">
          <span className="gormlinTranscript__roleLabel">{inputLabel(message.chronology?.provenance, accumulated(message))}</span>{message.chronology?.provenance?.transport === 'discord' && <DiscordMark />}<MessageTime createdAt={message.chronology?.createdAt} />
        </span>}
        <TranscriptOutcomeLabel label={presentation.outcomeLabels.get(message.id)} />
        {pendingInbox && <PendingInboxStatuses chips={pendingInbox.chips.filter((chip) => message.inboxItemIDs?.includes(chip.item.item_id))} control={pendingInbox} rowStateKey={rowStatePath(message.id)} />}
        <TranscriptMessageActions message={message} onBranch={onBranch} />
      </div>
      <div className="gormlinTranscript__segments" data-context-menu-message-content="">
        {message.role === 'user' && isRolloverHandoff(message.chronology?.provenance) ? <TranscriptHandoffCard text={markdownText(message.segments)} createdAt={message.chronology?.createdAt} onOpenLink={onOpenLink} rowStateKey={rowStatePath(message.id)} /> : message.segments.map((segment) => (
          <TranscriptSegmentView key={segment.id} segment={segment} renderToolCall={renderToolCall} thinkingDefaultOpen={thinkingDefaultOpen} thinkingStateVersion={thinkingDefaults.current.revision} failed={message.failed} plain={isOperatorTyped(message)} parentConversationId={parentConversationId} parentMessageId={message.chronology?.hostMessageId} onOpenChildResult={onOpenChildResult} onOpenLink={onOpenLink} rowStateKey={rowStatePath(message.id)} toolCallContext={transcriptSendAgainSource(presentation.messages, message.chronology?.operationId, parentConversationId)} />
        ))}
      </div>
    </article>
  );
  const handleMessageKeyDown = (event: KeyboardEvent<HTMLDivElement>) => onMessageNavKeyDown(event,
    presentation.messages.map((message) => message.id), (id) => {
      const window = event.currentTarget.querySelector<HTMLElement>('.gormlinTranscript__window');
      window?.dispatchEvent(new CustomEvent('gormlin-transcript-reveal', { detail: id }));
    });
  return (
    <div className="gormlinTranscript" data-empty={messages.length === 0} role={live ? 'log' : 'region'} aria-live={live ? undefined : 'off'} aria-label="Conversation transcript" onKeyDown={handleMessageKeyDown}>
      <div className="gormlinTranscript__measure">
        {messages.length === 0 && emptyMessage !== null && <p className="gormlinTranscript__empty">{emptyMessage}</p>}
        <GeneratedImageAccountLabels routes={turnRoutes}><TranscriptRowStateProvider><TranscriptWindow items={presentation.messages} renderItem={renderMessage} /></TranscriptRowStateProvider></GeneratedImageAccountLabels>
        {waitingReply && <TranscriptWaitingRow key={waitingReply.operationId} assistantLabel={assistantLabel}
          modelName={waitingReply.modelName} parkId={waitingReply.parkId} onOpenPolicyPark={onOpenPolicyPark} announce={announceWaiting} />}
        {localNotices}
      </div>
    </div>
  );
}
export const Transcript = memo(TranscriptView) as typeof TranscriptView;
export default Transcript;
