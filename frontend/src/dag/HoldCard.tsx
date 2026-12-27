import { useRef, useState, type MutableRefObject, type Ref } from 'react';
import type { DAGHoldAction, DAGHoldSnapshot } from '../bridge/generated/dag.gen';
import StatusIndicator from '../primitives/status-indicator/StatusIndicator';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';
import { RowMenuName, useRowMenu } from '../primitives/menu';
import { bindRowMenu } from '../primitives/menu/rowMenuTypes';
import { stateFor } from '../state-vocab';
import { copyFromRowMenu, openFromRowMenu } from '../control-plane/rowMenuActions';
import { holdMenu } from './holdRowMenu';

const statusFor = (hold: DAGHoldSnapshot) => {
  switch (hold.state) {
    case 'released': return stateFor('applied');
    case 'completed': return stateFor('completed');
    case 'failed': return stateFor('failed');
    case 'cancelled': return stateFor('cancelled');
    case 'interrupted': return stateFor('unavailable');
    case 'open': case 'ruled': case 'cancel_requested': return stateFor('holding');
    default: return stateFor('unavailable');
  }
};
// The undo model has exactly one cancel verb ("Cancel task", the button
// below). Its status/state copy is built from the same "Cancel" word rather
// than a separate "Cancellation" synonym, so the one action reads as one
// action everywhere it is reported.
const holdLabels: Readonly<Record<string, string>> = { open: 'Waiting for your decision.', ruled: 'Ruling recorded.', released: 'Ruling delivered to worker.', cancel_requested: 'Cancel requested; waiting for the outcome.', completed: 'Worker completed.', failed: 'Worker failed.', cancelled: 'Worker cancelled.', interrupted: 'Worker interrupted.' };
const holdStateText = (hold: DAGHoldSnapshot): string => holdLabels[hold.state] ?? 'Hold state unavailable.';
export const isActiveHold = (hold: DAGHoldSnapshot): boolean => hold.state === 'open' || hold.state === 'ruled' || hold.state === 'cancel_requested';

export interface HoldCardProps {
  readonly hold: DAGHoldSnapshot; readonly reply: string; readonly onReply: (value: string) => void;
  readonly onAction: (hold: DAGHoldSnapshot, action: DAGHoldAction) => void; readonly targetRef?: Ref<HTMLElement>; readonly replyRef?: Ref<HTMLTextAreaElement>; readonly selected: boolean;
  readonly surface: 'board' | 'admin';
  /** Shows the hold's run on this surface, when it can. */
  readonly onShowRun?: (runId: string) => void;
  readonly onOpenConversation?: (conversationId: string) => Promise<void>;
}

/** One worker hold with its rulings; its menu offers the same rulings, its run and worker conversation, and its id. */
export function HoldCard({ hold, reply, onReply, onAction, targetRef, replyRef, selected, surface, onShowRun, onOpenConversation }: HoldCardProps) {
  const [orderOpen, setOrderOpen] = useState(false);
  const replyBox = useRef<HTMLTextAreaElement | null>(null);
  const setReplyBox = (element: HTMLTextAreaElement | null) => {
    replyBox.current = element;
    if (typeof replyRef === 'function') replyRef(element); else if (replyRef) (replyRef as MutableRefObject<HTMLTextAreaElement | null>).current = element;
  };
  const menu = useRowMenu({ surface, kind: 'worker_hold', state: hold.state, id: hold.hold_id, label: `Hold actions for ${hold.question}` },
    bindRowMenu(holdMenu({ hold, canShowRun: onShowRun !== undefined, canOpenConversation: onOpenConversation !== undefined }), {
      reply: () => replyBox.current?.focus(), approve: () => onAction(hold, 'approve_proposal'), cancel_task: () => onAction(hold, 'cancel'),
      show_run: () => onShowRun?.(hold.run_id), open_conversation: () => { if (onOpenConversation) openFromRowMenu(onOpenConversation, hold.child.conversation_id, surface); },
      copy_hold_id: () => copyFromRowMenu(hold.hold_id, 'hold ID', surface) }));
  const hasProposal = Boolean(hold.proposal?.proposal_id); const rulingText = hold.ruling ? (hold.ruling.received_at ? 'Ruling received by the waiting worker.' : 'Ruling recorded; delivery is pending.') : 'No ruling recorded.';
  return <article ref={targetRef} tabIndex={-1} aria-label={`Worker hold: ${hold.question}`} className={`dagHolds__card${selected ? ' dagHolds__card--selected' : ''}`} {...menu.rowProps}>
    {selected && <p className="dagRuns__status">Selected task hold</p>}
    <div className="dagRuns__taskHeading"><StatusIndicator state={statusFor(hold)} /><RowMenuName menu={menu} label={`Actions for ${hold.question}`} className="rowMenu__name--wrap"><strong>{hold.question}</strong></RowMenuName><span>{rulingText}</span></div>
    <p>{holdStateText(hold)}</p>{hold.evidence && <p>{hold.evidence}</p>}
    {!hold.worker_available && !hold.can_reply && isActiveHold(hold) && <p className="dagRuns__warning">Worker unavailable{hold.unavailable_reason ? `: ${hold.unavailable_reason}` : '.'}</p>}
    {hasProposal && <details><summary>Proposed resolution</summary><p>{hold.proposal?.summary}</p><p>{hold.proposal?.resolution}</p>{!hold.can_approve && <p className="dagRuns__warning">Approval unavailable{hold.approval_unavailable_reason ? `: ${hold.approval_unavailable_reason}` : '.'}</p>}</details>}
    {hold.can_reply && <label className="dagHolds__reply">Reply to worker<textarea ref={setReplyBox} value={reply} maxLength={8192} rows={4} placeholder="Answer the worker — pick a ref, correct the order, or call it a failure. Ctrl+Enter releases the hold." onChange={(event) => onReply(event.target.value)} onKeyDown={(event) => { if (!inputMethodOwnsKey(event, 'hold_reply', 'board') && event.ctrlKey && event.key === 'Enter' && reply.trim()) { event.preventDefault(); onAction(hold, 'reply'); } }} /></label>}
    <div className="dagRuns__actions">{hold.can_reply && <button type="button" onClick={() => onAction(hold, 'reply')} disabled={!reply.trim()}>Reply &amp; release</button>}{isActiveHold(hold) && <button type="button" className="dagHolds__approve" onClick={() => onAction(hold, 'approve_proposal')} disabled={!hasProposal || !hold.can_approve} title={!hasProposal ? 'No proposed resolution is stored; approval unavailable.' : !hold.can_approve ? `Approval unavailable${hold.approval_unavailable_reason ? `: ${hold.approval_unavailable_reason}` : '.'}` : undefined}>Approve as proposed</button>}{hold.can_cancel && <button type="button" className="dagHolds__danger" onClick={() => onAction(hold, 'cancel')}>Cancel task</button>}<span className="dagHolds__spacer" aria-hidden="true" /><button type="button" className="dagHolds__orderToggle" aria-expanded={orderOpen} onClick={() => setOrderOpen((value) => !value)}><svg aria-hidden="true" width="14" height="14" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round"><rect x="1" y="1" width="10" height="10" rx="2" /><path d="M4.5 3.5v5M7.5 3.5v5" /></svg>Show the order</button></div>{orderOpen && <p className="dagHolds__order">{hold.order}</p>}
    <details><summary>Durable hold and ruling details</summary><p className="dagRuns__ids">Hold {hold.hold_id} · run {hold.run_id} · task {hold.task_id} · attempt {hold.attempt_id} · generation {hold.generation}</p><p className="dagRuns__ids">Operation {hold.operation_id} · work origin {hold.work_origin_id} · tool call {hold.tool_call_id} · child {hold.child.conversation_id}</p>{hold.ruling && <p className="dagRuns__ids">Ruling {hold.ruling.ruling_id} · command {hold.ruling.command_id} · receipt {hold.ruling.receipt_id} · action {hold.ruling.action}</p>}</details>
    {menu.element}
  </article>;
}
