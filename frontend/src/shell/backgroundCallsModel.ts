// What "Run in background" can act on, and the words for what happened. No React
// and no bridge client: the hook (useBackgroundCalls) and the fixture share it.
import type { JobWaiterTarget, LiveControlReply } from '../bridge/generated/liveControl.gen';
import { chordAria, chordText } from '../browser/browserChord';
import type { TranscriptSegment } from './Transcript';
import type { ShellMessage, ShellToolCall } from './transcriptModel';

/**
 * Tool calls whose running work the host can hand to the background: a
 * foreground exec runs as a command job the turn waits on, and only that wait
 * can be transferred (the job keeps running; its result is delivered later).
 * Other long calls (ask_user, a hold, an MCP or browser call, computer use, a
 * native agent's own tools) have no transferable owner, so nothing is offered.
 */
export const FOREGROUND_JOB_TOOLS: ReadonlySet<string> = new Set(['exec']);

export interface RunningCall { readonly conversationId: string; readonly operationId: string; readonly toolCallId: string }

export type BackgroundPhase = 'ready' | 'sending' | 'moved' | 'refused' | 'uncertain';
export type BackgroundSurface = 'chat' | 'board';
export type BackgroundTrigger = 'composer' | 'row' | 'keyboard';

/** One running command the turn waits on, matched to its transcript row by tool call id. */
export interface BackgroundCall extends RunningCall {
  readonly waiter: JobWaiterTarget;
  readonly startedAt?: string;
  readonly phase: BackgroundPhase;
}

function walk(conversationId: string, operationId: string | undefined, segments: readonly TranscriptSegment<ShellToolCall>[], out: RunningCall[]): void {
  for (const segment of segments) {
    if (segment.kind === 'input-item') { walk(conversationId, operationId, segment.segments, out); continue; }
    if (segment.kind !== 'tool-call' || segment.toolCall.kind !== 'live-tool-call' || operationId === undefined) continue;
    const call = segment.toolCall;
    if (call.status === 'running' && FOREGROUND_JOB_TOOLS.has(call.name) && call.toolCallId) out.push({ conversationId, operationId, toolCallId: call.toolCallId });
  }
}

/** The foreground command rows still running in one conversation's transcript. */
export function runningForegroundCalls(conversationId: string, messages: readonly ShellMessage[]): RunningCall[] {
  const out: RunningCall[] = [];
  for (const message of messages) walk(conversationId, message.chronology?.operationId, message.segments, out);
  return out;
}

/** The job a finished exec row was moved to, read from its own result (waiter_state transferred). */
export function movedJobOf(raw: string | undefined): { readonly jobId: string } | null {
  if (!raw || !raw.includes('transferred')) return null;
  try {
    const value: unknown = JSON.parse(raw);
    if (typeof value !== 'object' || value === null) return null;
    const row = value as Record<string, unknown>;
    return row.waiter_state === 'transferred' && typeof row.job_id === 'string' ? { jobId: row.job_id } : null;
  } catch { return null; }
}

export interface BackgroundOutcome { readonly phase: BackgroundPhase; readonly outcome: string; readonly reason: string; readonly disposition: string }

/**
 * The seam's pre-admission refusal: the move was refused before any command
 * record was written. Nothing was moved and nothing else changed, so it is a
 * plain refusal, not an outcome anyone has to go and check.
 */
const DETACH_NOT_APPLIED = 'ERR-JOB-DETACH-NOT-APPLIED';

/**
 * The host's settled command, read as one plain outcome. Never a code. The
 * host's disposition says what it found when the move reached the job: it
 * moved it (acted), it was already in the background, already over, already
 * being stopped, or not waiting at all.
 */
export function backgroundOutcomeOf(reply: LiveControlReply): BackgroundOutcome {
  const command = reply.command;
  const reason = command?.result?.reason ?? reply.error?.code ?? '';
  const disposition = command?.result?.disposition ?? '';
  const outcome = (phase: BackgroundPhase, name: string): BackgroundOutcome => ({ phase, outcome: name, reason, disposition });
  if (command?.state === 'detached' || disposition === 'already_background') return outcome('moved', 'moved');
  // A pre-admission refusal names its own code; it is a refusal, not uncertainty.
  const errorCode: string = reply.error?.code ?? '';
  if (errorCode === DETACH_NOT_APPLIED) return outcome('refused', 'not_applied');
  if (reply.error !== undefined || command === undefined || command.state === 'interrupted') return outcome('uncertain', 'unconfirmed');
  if (disposition === 'already_stopping') return outcome('refused', 'already_stopping');
  if (disposition === 'already_ended') return outcome('refused', reason === 'execution_deadline_before_detach' ? 'time_limit_first' : 'already_finished');
  if (disposition === 'not_found') return outcome('refused', 'not_waiting');
  return outcome('uncertain', 'unconfirmed');
}

/** Why one command did not move, in the tail of a press that moved another. */
const NOT_MOVED_TAIL: Readonly<Record<string, string>> = {
  not_applied: 'the move was refused before anything changed',
  already_finished: 'it had already finished',
  time_limit_first: 'it reached its time limit just before the move',
  already_stopping: 'it was already being stopped',
  not_waiting: 'it was no longer waiting',
};

/**
 * The tail naming the commands a press did not move, or '' when it moved them
 * all. A cause is named only for one such command: after a mixed press, saying
 * the rest "had finished or stopped" would claim something about a command that
 * was merely refused before anything changed.
 */
function notMovedTail(others: readonly string[]): string {
  if (others.length === 0) return '';
  if (others.length > 1) return ` ${others.length} other commands were not moved.`;
  return ` One other command was not moved: ${NOT_MOVED_TAIL[others[0] ?? ''] ?? 'it could not be moved'}.`;
}

/** The one sentence the person reads for a press, by what happened to each command. */
export function backgroundSentence(outcomes: readonly string[]): string {
  const moved = outcomes.filter((outcome) => outcome === 'moved').length;
  if (outcomes.includes('unconfirmed')) return 'Gormlin could not confirm that the command moved to the background. Check it in Jobs.';
  if (moved > 0) {
    const what = moved === 1 ? 'the command' : `${moved} commands`;
    return `Moved ${what} to the background. The agent carries on, and the result appears in this chat when it finishes. You can also find it in Jobs.${notMovedTail(outcomes.filter((outcome) => outcome !== 'moved'))}`;
  }
  if (outcomes.length > 0 && outcomes.every((outcome) => outcome === 'not_applied')) {
    return `Gormlin refused the move before anything changed, so no command was moved and this chat still waits on ${outcomes.length === 1 ? 'it' : 'them'}.`;
  }
  if (outcomes.length !== 1) return 'No command was moved.';
  if (outcomes.includes('already_finished')) return 'The command had already finished, so there was nothing to move.';
  if (outcomes.includes('time_limit_first')) return 'The command reached its time limit just before the move, so it was stopped instead.';
  if (outcomes.includes('already_stopping')) return 'The command was already being stopped, so it was not moved.';
  return 'The command was no longer waiting, so nothing was moved.';
}

/** Ctrl+B on Windows and Linux, Cmd+B on macOS, as text and as aria-keyshortcuts. */
export const backgroundShortcut = { text: chordText('B'), aria: chordAria('B') } as const;
