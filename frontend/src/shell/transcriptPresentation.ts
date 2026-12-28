import type { TranscriptMessage, TranscriptSegment } from './Transcript';

const STOPPED_NOTE = '\n\nThis turn was stopped before it finished. The completed work above is kept.';
// The notes seam.RetainedInterruptedContent appends to an interrupted turn:
// the provider's result was lost, or Gormlin stopped while named tools ran.
const PROVIDER_LOST_NOTE = '\n\nThe provider stopped before its final result was received. The work above is kept and the request will not be replayed.';
const STOPPED_TOOL_NOTE = /\n\nGormlin stopped while [^\n]+ (?:was running; (?:the command's result|its result) is unknown and it was|were running; their results are unknown and they were) not run again\.$/;

/** A turn whose terminal state is shown as one word in its message heading. */
export interface TurnOutcomeLabel {
  readonly outcome: 'cancelled' | 'interrupted';
  readonly operationId: string;
  /** Plain words on what happened, shown on hover; never a second row. */
  readonly cause?: string;
  readonly hostNoteOmitted: boolean;
  readonly outcomeRowsOmitted: number;
}

function outcomeValue(segment: TranscriptSegment): string | undefined {
  if (segment.kind !== 'tool-call' || !segment.toolCall || typeof segment.toolCall !== 'object') return undefined;
  const call = segment.toolCall as { kind?: string; outcome?: string };
  return call.kind === 'outcome' ? call.outcome : undefined;
}

/** The outcome row's own operator text. The generic labels the projection
 * writes when it has no cause only repeat the outcome word, so they are not a cause. */
function outcomeCause(segment: TranscriptSegment, outcome: string): string | undefined {
  const call = (segment.kind === 'tool-call' ? segment.toolCall ?? {} : {}) as { detail?: string; error?: { code?: string; message?: string } };
  if (call.error?.message) return call.error.code ? `${call.error.code}: ${call.error.message}` : call.error.message;
  const detail = call.detail?.trim();
  return !detail || detail === `durable outcome: ${outcome}` || detail === `Terminal outcome: ${outcome}.` ? undefined : detail;
}

/** The exact host note this outcome's partial content ends with, if any. */
function hostNote(text: string, outcome: string): string | undefined {
  if (outcome === 'cancelled') return text.endsWith(STOPPED_NOTE) ? STOPPED_NOTE : undefined;
  if (text.endsWith(PROVIDER_LOST_NOTE)) return PROVIDER_LOST_NOTE;
  return STOPPED_TOOL_NOTE.exec(text)?.[0];
}

/** Omit only the exact host suffix corroborated by the same operation's typed
 * failed outcome. Assistant prose, user quotes and canonical records stay intact. */
function compactFailedMessages<T>(messages: readonly TranscriptMessage<T>[]): readonly TranscriptMessage<T>[] {
  const suffixes = new Map<string, string[]>();
  for (const message of messages) for (const segment of message.segments) {
    const operation = message.chronology?.operationId;
    if (!operation || segment.kind !== 'tool-call' || typeof segment.toolCall !== 'object' || segment.toolCall === null) continue;
    const call = segment.toolCall as { kind?: string; outcome?: string; error?: {
      code?: string; cause?: { type?: string }; references?: { operationId?: string };
    } };
    if (call.kind !== 'outcome') continue;
    suffixes.delete(operation);
    if (call.outcome !== 'failed' || !call.error?.code || call.error.references?.operationId !== operation) continue;
    // Every host note seam.RetainedInterruptedContent writes for a failed turn.
    const base = `\n\nThis turn ended with ${call.error.code} (${call.error.cause?.type || 'not reported'})`;
    suffixes.set(operation, [`${base}. The completed work above is kept.`, `${base} before any reply arrived.`,
      `${base}. The refused partial reply was discarded.`,
      `${base}. The refused partial reply was discarded. The completed work above is kept.`]);
  }
  return messages.flatMap((message): TranscriptMessage<T>[] => {
    const candidates = message.chronology?.operationId ? suffixes.get(message.chronology.operationId) : undefined;
    if (!candidates || message.role !== 'assistant') return [message];
    const segments = message.segments.flatMap((segment): TranscriptSegment<T>[] => {
      const suffix = segment.kind === 'text' ? candidates.find((candidate) => segment.text.endsWith(candidate)) : undefined;
      if (segment.kind !== 'text' || !suffix) return [segment];
      const text = segment.text.slice(0, -suffix.length);
      return text ? [{ ...segment, text }] : [];
    });
    return segments.length ? [{ ...message, segments }] : [];
  });
}

/** A held job result the operator delivered by hand. The host declares it as origin wake
 * with the exact source ref job <32 lowercase hex> (internal/conversation/job_result_manual_delivery.go,
 * inbox.go). That tuple is metadata; the text is never inspected, and any other wake stays. */
const HELD_JOB_RESULT_REF = /^job [0-9a-f]{32}$/;
function heldJobResult(segment: { origin: string; sourceRef?: string }): boolean {
  return segment.origin === 'wake' && typeof segment.sourceRef === 'string'
    && segment.sourceRef.length === 36 && HELD_JOB_RESULT_REF.test(segment.sourceRef);
}

/** A row whose whole content is a job's own completion payload. The host declares
 * that origin (`InboxOrigin: "job"`, internal/conversation/job_result_wake_publish.go):
 * it is never inferred from text, and nothing here parses it. An item the
 * operator edited, and a child-result card the host declared, are that row's
 * content too, so both stay verbatim. */
function jobPayloadSegment<T>(segment: TranscriptSegment<T>): boolean {
  if (segment.kind !== 'inbox' && segment.kind !== 'input-item') return false;
  return (segment.origin === 'job' || heldJobResult(segment)) && segment.childResult === undefined
    && (segment.editedBy === undefined || segment.editedBy === '');
}

/** Move each job payload out of the text and into jobResult, so the transcript draws it as a notice in
 * words, and Copy, Edit and Send again never carry it. The row, its turn and its delivery state stay. */
function markJobNotices<T>(messages: readonly TranscriptMessage<T>[]): readonly TranscriptMessage<T>[] {
  return messages.map((message) => !message.segments.some(jobPayloadSegment) ? message : { ...message,
    segments: message.segments.map((segment): TranscriptSegment<T> => {
      if (!jobPayloadSegment(segment)) return segment;
      if (segment.kind === 'inbox') return { ...segment, text: '', jobResult: segment.text };
      if (segment.kind === 'input-item') return { ...segment, segments: [], jobResult: segment.segments.map((part) => part.kind === 'text' ? part.text : '').join('') };
      return segment;
    }) });
}

export function isJobNotice<T>(segment: TranscriptSegment<T>): boolean {
  return (segment.kind === 'inbox' || segment.kind === 'input-item') && segment.jobResult !== undefined;
}
/** Join a stopped or interrupted turn's terminal outcome to its message heading
 * as one word. The saved transcript remains unchanged: only that outcome's row
 * and the exact host note for it are omitted, and only for an operation whose
 * latest recorded outcome is that stop or interruption. */
export function compactStoppedMessages<T>(messages: readonly TranscriptMessage<T>[]): {
  messages: readonly TranscriptMessage<T>[]; stoppedMessageIDs: ReadonlySet<string>;
  interruptedMessageIDs: ReadonlySet<string>; outcomeLabels: ReadonlyMap<string, TurnOutcomeLabel>;
} {
  const visibleMessages = compactFailedMessages(markJobNotices(messages));
  const latestOutcomes = new Map<string, { outcome: string; cause?: string }>();
  for (const message of visibleMessages) for (const segment of message.segments) {
    const outcome = outcomeValue(segment);
    if (outcome !== undefined && message.chronology?.operationId) latestOutcomes.set(message.chronology.operationId, { outcome, cause: outcomeCause(segment, outcome) });
  }
  const turns = new Map<string, { -readonly [K in keyof TurnOutcomeLabel]: TurnOutcomeLabel[K] }>();
  for (const [operationId, { outcome, cause }] of latestOutcomes) {
    if (outcome === 'cancelled' || outcome === 'interrupted') turns.set(operationId, { outcome, operationId, cause, hostNoteOmitted: false, outcomeRowsOmitted: 0 });
  }
  const output: TranscriptMessage<T>[] = [];
  for (const message of visibleMessages) {
    const turn = turns.get(message.chronology?.operationId ?? '');
    if (!turn) { output.push(message); continue; }
    const segments = message.segments.filter((segment) => {
      const omit = outcomeValue(segment) === turn.outcome;
      if (omit) turn.outcomeRowsOmitted += 1;
      return !omit;
    }).flatMap((segment): TranscriptSegment<T>[] => {
      const note = message.role === 'assistant' && segment.kind === 'text' ? hostNote(segment.text, turn.outcome) : undefined;
      if (segment.kind !== 'text' || note === undefined) return [segment];
      turn.hostNoteOmitted = true;
      // The host's own sentence about this interruption is the most specific cause.
      if (turn.cause === undefined) turn.cause = note.trim();
      const text = segment.text.slice(0, -note.length);
      return text ? [{ ...segment, text }] : [];
    });
    if (segments.length > 0 || message.role === 'assistant') output.push({ ...message, segments });
  }
  const stoppedMessageIDs = new Set<string>(); const interruptedMessageIDs = new Set<string>();
  const outcomeLabels = new Map<string, TurnOutcomeLabel>();
  for (const [operation, turn] of turns) {
    const candidates = output.filter((message) => message.role === 'assistant' && message.chronology?.operationId === operation);
    const content = candidates.filter((message) => message.segments.length > 0);
    const last = content[content.length - 1] ?? candidates[0];
    if (!last) continue;
    (turn.outcome === 'cancelled' ? stoppedMessageIDs : interruptedMessageIDs).add(last.id);
    outcomeLabels.set(last.id, turn);
  }
  return { messages: output.filter((message) => message.segments.length > 0 || outcomeLabels.has(message.id)),
    stoppedMessageIDs, interruptedMessageIDs, outcomeLabels };
}

/** Inbox identity survives acceptance even when a single human input paints as
 * normal prose. Text equality is never used to suppress a message. */
export function representedInboxIDs(messages: readonly TranscriptMessage[]): ReadonlySet<string> {
  const ids = new Set<string>();
  const visit = (segments: readonly TranscriptSegment[]) => {
    for (const segment of segments) {
      if (segment.kind === 'inbox') segment.itemIDs.forEach((id) => ids.add(id));
      if (segment.kind === 'input-item') { ids.add(segment.itemID); visit(segment.segments); }
    }
  };
  for (const message of messages) { message.inboxItemIDs?.forEach((id) => ids.add(id)); visit(message.segments); }
  return ids;
}
