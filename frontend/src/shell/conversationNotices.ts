import type { ConversationController } from './conversationControllerState';
import { mergeChronologyGroups } from './conversationFrameChronology';
import { outcomeRow, typedErrorRow, type ShellMessage } from './transcriptModel';
import type { ConversationNotice } from '../bridge/generated/conversationNotice.gen';
import { asRefusalCause, type RefusalCause } from '../bridge/refusalCause';
import { queuedInChat } from './pendingInboxLine';

function noticeKey(notice: ConversationNotice): string { return JSON.stringify([notice.code, notice.message, notice.anchor_operation_id || '']); }
export function noticeFromRow(item: ConversationController, row: ShellMessage): ConversationNotice | null {
  if (row.notice) return row.notice;
  const segment = row.segments.find((part) => part.kind === 'tool-call');
  if (segment?.kind !== 'tool-call' || segment.toolCall.kind !== 'typed-error') return null;
  return { notice_id: row.id, conversation_id: item.id, code: segment.toolCall.code, message: segment.toolCall.message,
    anchor_operation_id: row.chronology?.operationId, generation: row.chronology?.generation ?? item.coordinate.generation,
    sequence: row.chronology?.sequence ?? item.throughSequence + 0.5, historical: segment.toolCall.historical === true,
    occurrences: [{ event_id: row.id, observed_at: row.chronology?.createdAt || '' }] };
}
// Host context notices (internal/message/context_overflow_notice.go) are not
// error stacks: a compaction is a completed row, and a reply cut off at the
// context window is a failed row that stays readable instead of collapsing to
// "Earlier error" once the turn commits.
const CONTEXT_COMPACTED = new Set(['context_compacted_to_fit', 'context_compacted_retry_stopped',
  'context_compacted_retry_paused', 'context_compacted_retry_failed',
  // A controlled compaction that continued in the same chat (internal/conversation/context_handoff_inplace.go).
  'context_handoff_compacted',
  // A route pool's fallback use (internal/message/route_pool_report.go). Its choice line is not shown (mergeNoticeHistory).
  'route_pool_fallback']);
function hostContextNoticeRow(notice: ConversationNotice): ShellMessage | null {
  if (notice.code === 'context_window_reached') return outcomeRow('failed', notice.message);
  return CONTEXT_COMPACTED.has(notice.code) ? outcomeRow('completed', notice.message) : null;
}
export function noticeRow(notice: ConversationNotice): ShellMessage {
  const row = hostContextNoticeRow(notice) ?? typedErrorRow(notice.code, notice.message);
  return { ...row, id: `notice-${notice.notice_id}`, notice,
    segments: row.segments.map((segment) => segment.kind === 'tool-call' && segment.toolCall.kind === 'typed-error'
      ? { ...segment, toolCall: { ...segment.toolCall, historical: notice.historical, occurrences: notice.occurrences } } : segment),
    chronology: { groupId: `notice:${notice.notice_id}`, operationId: notice.anchor_operation_id,
      createdAt: notice.occurrences[0]?.observed_at || '', generation: notice.generation, sequence: notice.sequence, source: 'retained' } };
}
export function mergeNoticeHistory(item: ConversationController, durable: readonly ConversationNotice[]): readonly ShellMessage[] {
  const conditions = new Map<string, ConversationNotice>();
  const localClasses = new Map<string, RefusalCause>();
  for (const row of item.notices) {
    const notice = noticeFromRow(item, row);
    const segment = row.segments.find((part) => part.kind === 'tool-call');
    const classified = segment?.kind === 'tool-call' && segment.toolCall.kind === 'typed-error' ? asRefusalCause(segment.toolCall.causeType) : undefined;
    if (notice && classified) localClasses.set(noticeKey(notice), classified);
  }
  for (const notice of [...item.notices.map((row) => noticeFromRow(item, row)).filter((value): value is ConversationNotice => value !== null), ...durable]) {
    const key = noticeKey(notice); const prior = conditions.get(key);
    const occurrences = new Map([...(prior?.occurrences ?? []), ...notice.occurrences].map((event) => [event.event_id, event]));
    conditions.set(key, { ...notice, occurrences: [...occurrences.values()] });
  }
  // Auto's model choice is not a row in the chat (project lead, 2026-11-10: it showed as "completed", out of order, and read as
  // the model having stopped when it had only been picked). The host still logs the choice; a fallback keeps its row.
  // Memory recall that could not be completed is the host's own matter and is not a row either; it is in the host log.
  return [...conditions.values()].filter((notice) => notice.code !== 'route_pool_choice' && notice.code !== 'palace_whiff_incomplete').map((notice) => {
    const row = noticeRow(notice); const classified = localClasses.get(noticeKey(notice));
    return classified ? { ...row, segments: row.segments.map((segment) => segment.kind === 'tool-call' && segment.toolCall.kind === 'typed-error'
      ? { ...segment, toolCall: { ...segment.toolCall, causeType: classified } } : segment) } : row;
  });
}

export function mergeLocalNotices(item: ConversationController, messages: readonly ShellMessage[], busy: boolean): ShellMessage[] {
  // The reason a message came back is not an earlier one while that message is still unsent; the host folds it when the message goes.
  const unsent = new Set(item.inbox.filter((row) => row.state === 'failed' && queuedInChat(row.origin)).map((row) => row.item_id));
  const notices = mergeNoticeHistory(item, []).map((notice) => ({ ...notice, segments: notice.segments.map((segment) => {
    if (segment.kind !== 'tool-call' || segment.toolCall.kind !== 'typed-error') return segment;
    const failure = segment.toolCall;
    const busyRefusal = failure.code === 'ERR-CONVERSATION-BUSY' || /conversation is busy|reply is still running/i.test(failure.message);
    const laterHead = !unsent.has(notice.chronology?.operationId ?? '') && notice.chronology?.generation !== undefined && item.coordinate.generation > notice.chronology.generation;
    return (busyRefusal && !busy) || laterHead ? { ...segment, toolCall: { ...failure, historical: true } } : segment;
  }) }));
  // Keep a notice beside its owning operation even after hydration replaces
  // stream frames with baseline messages. Older unanchored notices retain their
  // original relative order rather than being recopied on every poll.
  const unanchored: ShellMessage[] = []; const joined = [...messages];
  for (const notice of notices) {
    const operation = notice.chronology?.operationId;
    let index = -1;
    if (operation) joined.forEach((row, position) => { if (row.chronology?.operationId === operation) index = position; });
    if (index >= 0) joined.splice(index + 1, 0, notice); else unanchored.push(notice);
  }
  return mergeChronologyGroups(joined, unanchored);
}
