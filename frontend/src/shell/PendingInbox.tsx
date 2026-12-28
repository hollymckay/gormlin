import { useEffect, useState, type Dispatch, type SetStateAction } from 'react';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import type { PendingInboxChip } from './useConversationInbox';
import type { InboxRemoval } from './inboxRemove';
import type { StopNote } from './useStopNotes';
import { typedErrorOf } from './transcriptModel';
import { reviewFeedbackText } from './reviewFeedbackInput';
import { inboxDeliveryUncertain, queuedGlyphState, queuedInChat, queuedPreview, queuedStateWord, stateWordShown } from './pendingInboxLine';
import { StatusIndicator } from '../primitives/status-indicator';
import { stateFor } from '../state-vocab';
import './PendingInbox.css';
import { rowStateChild, useTranscriptRowValue } from './TranscriptRowState';

export interface InboxComposerControl {
  readonly chips: readonly PendingInboxChip[];
  readonly busy: boolean;
  /** The answer to the last Stop press, while there is one. */
  readonly stopNote?: StopNote;
  readonly interrupt: () => Promise<void>;
  readonly escape: () => boolean;
  readonly edit: (chip: PendingInboxChip, text: string) => Promise<void>;
  readonly remove: (chip: PendingInboxChip) => Promise<InboxRemoval>;
  readonly retry: (chip: PendingInboxChip) => Promise<void>;
  readonly restore: (chip: PendingInboxChip, text?: string) => Promise<void>;
  readonly returnUndelivered: (chip: PendingInboxChip) => Promise<void>;
  readonly pauseEdit: (chip: PendingInboxChip) => void;
  readonly cancelEdit: (chip: PendingInboxChip) => void;
}

const textOf = (chip: PendingInboxChip) => chip.item.content.blocks.filter((block) => block.type === 'text').map((block) => block.text).join('\n');
const deliveryUncertain = (chip: PendingInboxChip) => inboxDeliveryUncertain(chip.item);
const moving = (chip: PendingInboxChip) => chip.item.cause === 'rollover_settlement_pending';
// Still waiting to be delivered: its row says "Queued" and explains nothing of the host's checks.
const waiting = (chip: PendingInboxChip) => !['failed', 'removed', 'cancelled'].includes(chip.item.state);
// The person can always take their own waiting message back, whatever the host is saving about it; if the model already has it, the host says so in its reply.
const removable = (chip: PendingInboxChip) => !moving(chip) && (chip.held || chip.item.state === 'pending');
const editable = (chip: PendingInboxChip) => removable(chip) && !chip.submitting && !chip.retryable && !chip.error;
// Opens a menu only when the menu has a control in it.
const actionable = (chip: PendingInboxChip) => removable(chip) || !waiting(chip) || deliveryUncertain(chip) || Boolean(chip.error);

/** A shared batch heading needs one copy of an identical passive status.
 * Every actionable item keeps its own controls and original inbox identity. */
export function PendingInboxStatuses({ chips, control, rowStateKey }: { chips: readonly PendingInboxChip[]; control: InboxComposerControl; rowStateKey?: string }) {
  const passive = new Set<string>();
  return <>{chips.filter((chip) => {
    if (actionable(chip)) return true;
    const status = queuedStateWord(chip.item);
    if (passive.has(status)) return false;
    passive.add(status); return true;
  }).map((chip) => <PendingInboxStatus key={chip.item.item_id} chip={chip} control={control}
    rowStateKey={rowStateKey === undefined ? undefined : rowStateChild(rowStateKey, chip.item.item_id)} />)}</>;
}

/** Message actions live with that message's state word. Opening these controls
 * never creates another delivery path or duplicates its content. `subject`
 * names the row the word belongs to, for its accessible name. */
type PendingInboxStatusProps = { chip: PendingInboxChip; control: InboxComposerControl; subject?: string; rowStateKey?: string };
type StatusStateProps = { editing: boolean; setEditing: Dispatch<SetStateAction<boolean>>; draft: string; setDraft: Dispatch<SetStateAction<string>>;
  error: string; setError: Dispatch<SetStateAction<string>>; busy: boolean; setBusy: Dispatch<SetStateAction<boolean>>;
  actionsOpen: boolean; setActionsOpen: Dispatch<SetStateAction<boolean>> };

export function PendingInboxStatus(props: PendingInboxStatusProps) {
  return props.rowStateKey === undefined ? <LocalPendingInboxStatus {...props} /> : <TranscriptPendingInboxStatus {...props} rowStateKey={props.rowStateKey} />;
}

function LocalPendingInboxStatus({ chip, control, subject }: PendingInboxStatusProps) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [actionsOpen, setActionsOpen] = useState(false);
  return <PendingInboxStatusView chip={chip} control={control} subject={subject} state={{ editing, setEditing, draft, setDraft, error, setError, busy, setBusy, actionsOpen, setActionsOpen }} />;
}

function TranscriptPendingInboxStatus({ chip, control, subject, rowStateKey }: PendingInboxStatusProps & { rowStateKey: string }) {
  const [editing, setEditing] = useTranscriptRowValue(rowStateKey, 'inbox.editing', false);
  const [draft, setDraft] = useTranscriptRowValue(rowStateKey, 'inbox.draft', '');
  const [error, setError] = useTranscriptRowValue(rowStateKey, 'inbox.error', '');
  const [busy, setBusy] = useTranscriptRowValue(rowStateKey, 'inbox.busy', false);
  const [actionsOpen, setActionsOpen] = useTranscriptRowValue(rowStateKey, 'inbox.actionsOpen', false);
  return <PendingInboxStatusView chip={chip} control={control} subject={subject} state={{ editing, setEditing, draft, setDraft, error, setError, busy, setBusy, actionsOpen, setActionsOpen }} />;
}

function PendingInboxStatusView({ chip, control, subject, state }: PendingInboxStatusProps & { state: StatusStateProps }) {
  const { editing, setEditing, draft, setDraft, error, setError, busy, setBusy, actionsOpen, setActionsOpen } = state;
  const canEdit = editable(chip);
  useEffect(() => { if (chip.error) setActionsOpen(true); }, [chip.error, setActionsOpen]);
  const word = chip.refused ? 'Send refused' : chip.error ? 'Send failed' : queuedStateWord(chip.item);
  const glyph = <StatusIndicator state={stateFor(chip.error ? 'failed' : queuedGlyphState(chip.item))} showWord={false} />;
  const act = async (action: Promise<unknown>) => {
    setBusy(true);
    try { await action; setError(''); setEditing(false); }
    catch (failure) { setError(typedErrorOf(failure)?.message || (failure instanceof Error ? failure.message : 'The pending message could not be changed.')); }
    finally { setBusy(false); }
  };
  if (!actionable(chip) && !editing && !chip.error && !stateWordShown(chip.item)) return null; // taken for a turn: sent, no word
  if (!actionable(chip) && !editing) return <span className="pendingInbox__status" role="status" aria-label={subject ? `${word}, ${subject}` : undefined}>{glyph}{word}</span>;
  return <details className="pendingInbox__actions" open={actionsOpen}>
    <summary className="target-size" aria-label={subject ? `${word}, ${subject}, options` : undefined} onClick={(event) => { event.preventDefault(); setActionsOpen((value) => !value); }}><span className="pendingInbox__state">{glyph}{word}</span></summary>
    <div className="pendingInbox__actionBody">
      {chip.item.cause && !waiting(chip) && <span>{deliveryUncertain(chip) ? 'This message may already have reached the model. Sending another copy could duplicate it.' : chip.item.cause}</span>}
      {editing ? <><textarea aria-label="Edit pending message" value={draft} onChange={(event) => setDraft(event.target.value)} />
        <button type="button" disabled={busy || !canEdit} onClick={() => void act(control.edit(chip, draft))}>Save</button>
        <button type="button" disabled={busy} onClick={() => { control.cancelEdit(chip); setEditing(false); }}>Cancel edit</button>
        {!canEdit && chip.restorable && <button type="button" disabled={busy} onClick={() => void act(control.restore(chip, draft))}>Copy edits to composer</button>}
      </> : canEdit && <button type="button" disabled={busy} onClick={() => { control.pauseEdit(chip); setDraft(textOf(chip)); setEditing(true); }}>Edit</button>}
      {removable(chip) && <button type="button" disabled={busy} onClick={() => void act(control.remove(chip))}>Remove</button>}
      {chip.restorable && !chip.submitting && !editing && <button type="button" disabled={busy} onClick={() => void act(control.restore(chip))}>Move back to composer to edit</button>}
      {(chip.item.state === 'failed' || chip.item.state === 'removed') && !deliveryUncertain(chip) && <button type="button" disabled={busy} onClick={() => void act(control.restore(chip))}>Restore to composer</button>}
      {chip.item.state === 'failed' && <button type="button" disabled={busy} onClick={() => void act(control.remove(chip))}>Dismiss</button>}
      {chip.retryable && <button type="button" disabled={busy || chip.submitting} onClick={() => void act(control.retry(chip))}>Retry</button>}
      {(error || chip.error) && <span role="alert">{error || chip.error}</span>}
    </div>
  </details>;
}

/** One of the person's waiting messages, one line: "You", the first line of
 * its text, and its state word with that message's controls. The full message
 * is drawn in the transcript once it is delivered; Copy takes the whole text. */
function PendingInboxLine({ chip, control }: { chip: PendingInboxChip; control: InboxComposerControl }) {
  const text = reviewFeedbackText(chip.item) ?? textOf(chip);
  const blocks = chip.item.content.blocks;
  const preview = queuedPreview(text, blocks.filter((block) => block.type === 'image').length, blocks.filter((block) => block.type === 'document').length);
  return <div className="pendingInbox__line" data-inbox-item={chip.item.item_id}
    data-context-menu-message-id={chip.item.item_id} data-context-menu-markdown={text}
    data-context-menu-failed={chip.item.state === 'failed' && !deliveryUncertain(chip) ? 'true' : 'false'}>
    <span className="pendingInbox__from">You</span>
    {preview !== '' && <span className="pendingInbox__text" title={preview}>{preview}</span>}
    <PendingInboxStatus chip={chip} control={control} subject={preview === '' ? 'You' : `You, ${preview}`} />
    {sendNowable(chip) && <button type="button" className="pendingInbox__sendNow target-size"
      title="Send now: deliver at once and interrupt the running turn" aria-label={`Send now, ${preview === '' ? 'your message' : preview}`}
      onClick={() => {
        reportActiveUIEvent({ level: 'info', event: 'chat.inbox.send_now', surface: 'chat', fields: { item_id: chip.item.item_id } });
        void control.interrupt().catch((failure: unknown) => reportActiveUIEvent({ level: 'warn', event: 'chat.inbox.send_now_failed',
          surface: 'chat', cause: bridgeFailureText(failure), fields: { item_id: chip.item.item_id } }));
      }}>Send now</button>}
  </div>;
}

// A message still waiting its turn (held in the composer's hold, or queued on the host) can jump the queue.
const sendNowable = (chip: PendingInboxChip) => !chip.error && !chip.submitting && !chip.retryable && (chip.held || chip.item.state === 'pending');

/** The chat's queued list: the person's own waiting messages only. Input from
 * a worker, another agent, a job, a goal or a wake is not drawn here while it
 * waits; what the composer and host send is unchanged. */
export function PendingInbox({ control }: { control?: InboxComposerControl }) {
  const mine = control?.chips.filter((chip) => queuedInChat(chip.item.origin)) ?? [];
  // A message that was not delivered does not stay as a row: its text goes
  // back into the composer, unsent, once, and the row is gone. The queue's
  // owner keeps that decision, so every surface that shows the same message
  // takes it back exactly once.
  const undelivered = mine.filter((chip) => chip.item.state === 'failed' && !deliveryUncertain(chip));
  useEffect(() => {
    if (!control) return;
    for (const chip of undelivered) void control.returnUndelivered(chip);
  });
  const chips = mine.filter((chip) => waiting(chip) || deliveryUncertain(chip) || Boolean(chip.error));
  if (!control || chips.length === 0) return null;
  return <div className="pendingInbox" role="group" aria-label="Queued messages">
    {chips.map((chip) => <PendingInboxLine key={chip.item.item_id} chip={chip} control={control} />)}
  </div>;
}
