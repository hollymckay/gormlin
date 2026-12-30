import type { ConversationAttachment, ConversationFrame, ConversationHistoryPage } from '../bridge/generated/conversation.gen';
import { computerUseFrameScopes } from './computerUsePresentation';
import { historicalFailure } from './conversationFrameBasics';
import { projectConversationFrames, type ProjectedOperation } from './conversationFrameProjection';
import { isHistoryTruncated } from './historyResultExpand';
import { entryRows } from './transcriptCanonical';
import type { ShellMessage } from './transcriptModel';

interface HistoryGroup {
  readonly id: string;
  readonly rows: readonly ShellMessage[];
  readonly completedMessageIds: readonly string[];
  readonly terminals: readonly ProjectedOperation[];
  readonly terminalOnly: boolean;
  /** What the host sent for this turn. */
  readonly bytes: number;
}

export interface ConversationHistoryWindow {
  readonly attachment: ConversationAttachment;
  readonly groups: readonly HistoryGroup[];
  readonly olderCursor?: string;
  readonly prependCount: number;
  readonly loadingOlder: boolean;
  readonly olderFailure: 'retry' | 'refresh' | null;
}

/** A tool result the host shortened keeps where to read it back whole. */
function withHistoryRef(segment: ShellMessage['segments'][number], conversationId: string, entryId: string): ShellMessage['segments'][number] {
  if (segment.kind !== 'tool-call' || segment.toolCall.kind !== 'live-tool-call' || !isHistoryTruncated(segment.toolCall.resultMetadata)) return segment;
  return { ...segment, toolCall: { ...segment.toolCall, historyRef: { conversationId, entryId } } };
}

function projectHistory(page: ConversationHistoryPage, conversationId: string, pending: readonly ConversationFrame[] = []): HistoryGroup[] {
  const computerUse = computerUseFrameScopes(pending);
  return page.items.map((item) => {
    const entries = item.entries ?? [];
    const frames = item.terminal_frames ?? [];
    const projected = projectConversationFrames(entryRows(entries, computerUse), frames);
    return {
      id: item.entry_id,
      rows: projected.messages.map((row, index) => ({
        ...row,
        id: `history-${item.entry_id}-${index}`,
        segments: row.segments.map((segment, part) => ({ ...withHistoryRef(segment, conversationId, item.entry_id), id: `history-${item.entry_id}-${index}-${part}` })),
      })),
      completedMessageIds: entries.filter((entry) => entry.Outcome === 'completed' || !entry.Outcome).map((entry) => entry.MessageID),
      terminals: projected.operations,
      terminalOnly: entries.length === 0,
      bytes: JSON.stringify(item).length,
    };
  });
}

export function hydrateHistory(page: ConversationHistoryPage, attachment: ConversationAttachment,
  pending: readonly ConversationFrame[], previous: ConversationHistoryWindow | null): ConversationHistoryWindow {
  const newest = projectHistory(page, attachment.conversation_id, pending);
  // A shared boundary proves the old prefix leads into this snapshot. A
  // disjoint newest page gets its own cursor so we cannot leave a hidden gap.
  const overlap = previous?.olderFailure === 'refresh' ? -1
    : previous?.groups.findIndex((group) => group.id === newest[0]?.id) ?? -1;
  if (previous && overlap >= 0) return {
    attachment, groups: [...previous.groups.slice(0, overlap), ...newest], olderCursor: previous.olderCursor,
    prependCount: previous.prependCount, loadingOlder: false, olderFailure: null,
  };
  return { attachment, groups: newest, olderCursor: page.older_cursor,
    prependCount: previous?.prependCount ?? 0, loadingOlder: false, olderFailure: null };
}

export function prependHistory(history: ConversationHistoryWindow, page: ConversationHistoryPage): ConversationHistoryWindow {
  const known = new Set(history.groups.map((group) => group.id));
  const older = projectHistory(page, history.attachment.conversation_id).filter((group) => !known.has(group.id));
  return { ...history, groups: [...older, ...history.groups], olderCursor: page.older_cursor,
    prependCount: history.prependCount + (older.length > 0 ? 1 : 0), loadingOlder: false, olderFailure: null };
}

export function historyProjection(history: ConversationHistoryWindow, visible: readonly ConversationFrame[]) {
  const terminalOnly = new Set<string>();
  const groups: (readonly ShellMessage[])[] = [];
  let laterCompleted = false;
  for (let index = history.groups.length - 1; index >= 0; index--) {
    const group = history.groups[index];
    if (group.terminalOnly) for (const op of group.terminals) terminalOnly.add(op.operationId);
    groups.push(laterCompleted ? group.rows.map(historicalFailure) : group.rows);
    laterCompleted ||= group.completedMessageIds.length > 0;
  }
  return {
    rows: groups.reverse().flat(),
    // The durable terminal group owns its transcript position. Real frames
    // racing with that snapshot still count toward coverage and ACK.
    frames: terminalOnly.size === 0 ? visible : visible.filter((frame) => !terminalOnly.has(frame.operation_id)),
  };
}
