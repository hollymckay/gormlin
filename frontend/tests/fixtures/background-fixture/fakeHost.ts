import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ShellMessage, ShellToolCall } from '../../../src/shell/transcriptModel';
import type { TranscriptSegment } from '../../../src/shell/Transcript';
import type { BackgroundCallsClient } from '../../../src/shell/backgroundCallsRun';
import { SchemaStateChanged } from '../../../src/bridge/generated/stateChanged.gen';

/** What the fake host does with the next Run in background press. */
export type PressOutcome = 'moved' | 'already_finished' | 'time_limit_first' | 'already_stopping' | 'unconfirmed';
type CommandState = 'waiting' | 'moved' | 'finished' | 'stopped';
interface Command { readonly conversationId: string; readonly operationId: string; readonly toolCallId: string; readonly jobId: string; readonly text: string; readonly startedAt: number; state: CommandState }
interface Conversation { readonly id: string; readonly title: string; messages: ShellMessage[]; busy: boolean; draft: string }
type Segment = TranscriptSegment<ShellToolCall>;

const FINISH_AFTER_MOVE_MS = 8_000;
const chronology = (operationId: string, at: number) => ({ groupId: operationId, createdAt: new Date(at).toISOString(), source: 'retained' as const, operationId });
const text = (id: string, value: string): Segment => ({ kind: 'text', id, text: value });
const exec = (command: Command, status: 'running' | 'done' | 'error', result?: string, errorMessage?: string): Segment => ({ kind: 'tool-call', id: `seg-${command.toolCallId}`,
  toolCall: { kind: 'live-tool-call', toolCallId: command.toolCallId, name: 'exec', arguments: { command: command.text, timeout_seconds: 900 }, status, result, errorMessage } });
const movedResult = (command: Command) => JSON.stringify({ job_id: command.jobId, job_attempt_id: `${command.jobId}-a`, status: 'in_progress', job_state: 'running', waiter_state: 'transferred',
  notice: `This command was moved to the background and is still running as job ${command.jobId}. It has no time limit now: it runs until it ends or is cancelled.`, stdout: 'building…\n', stderr: '', output_state: 'in_progress' });
const finishedResult = (command: Command) => JSON.stringify({ job_id: command.jobId, status: 'terminal', job_state: 'terminal', waiter_state: 'terminal', outcome: 'succeeded', exit_code: 0, stdout: 'done\n', stderr: '', output_state: 'complete' });
// The wake input the host queues for the parent conversation: the terminal job result, as the transcript shows it today.
const jobResultText = (command: Command) => JSON.stringify({ schema_version: 'gormlin.job.terminal-result.v1', result: { source: { job_id: command.jobId, job_attempt_id: `${command.jobId}-a` },
  outcome: 'succeeded', reason_code: 'root_zero_group_empty', exit: { root_exit_code: 0 } } });

/**
 * A page-only host: two conversations whose turns wait on commands, a live
 * control that answers like the real one, and the job result that arrives once
 * when a moved command finishes. Nothing leaves the page.
 */
export function useFakeHost(log: (line: string) => void) {
  const start = useRef(Date.now());
  const commands = useRef<Command[]>([]);
  const store = useRef<Record<string, Conversation>>({});
  const listeners = useRef(new Set<(event: { schema_version: string; correlation_id: string; payload: Record<string, unknown> }) => void>());
  const timers = useRef(new Set<number>());
  const [version, setVersion] = useState(0);
  const generation = useRef(0);
  const [outcome, setOutcome] = useState<PressOutcome>('moved');
  const outcomeRef = useRef(outcome); outcomeRef.current = outcome;
  const logRef = useRef(log); logRef.current = log;
  const changed = useCallback(() => setVersion((value) => value + 1), []);
  const later = useCallback((ms: number, run: () => void) => { const timer = window.setTimeout(() => { timers.current.delete(timer); run(); }, ms); timers.current.add(timer); }, []);
  useEffect(() => () => { for (const timer of timers.current) window.clearTimeout(timer); }, []);

  const replaceSegment = (command: Command, segment: Segment) => {
    const item = store.current[command.conversationId];
    item.messages = item.messages.map((message) => ({ ...message, segments: message.segments.map((part) => part.id === `seg-${command.toolCallId}` ? segment : part) }));
  };
  const appendToTurn = (conversationId: string, operationId: string, segments: Segment[]) => {
    const item = store.current[conversationId];
    item.messages = item.messages.map((message) => message.id === `turn-${operationId}` ? { ...message, segments: [...message.segments, ...segments] } : message);
  };
  const begin = useCallback((conversationId: string, operationId: string, index: number, commandText: string) => {
    const command: Command = { conversationId, operationId, toolCallId: `call-${conversationId}-${index}`, jobId: `job-${conversationId}-${index}`, text: commandText, startedAt: Date.now(), state: 'waiting' };
    commands.current.push(command);
    appendToTurn(conversationId, operationId, [exec(command, 'running')]);
    for (const listener of listeners.current) listener({ schema_version: SchemaStateChanged, correlation_id: '', payload: { topic: 'jobs', scope: 'global', sequence: commands.current.length } });
    return command;
  }, []);

  if (Object.keys(store.current).length === 0) {
    const at = start.current;
    store.current = {
      'conv-chat': { id: 'conv-chat', title: 'Ship the site', busy: true, draft: '', messages: [
        { id: 'u-1', role: 'user', segments: [text('u-1-t', 'Build the site, then tell me what changed.')], chronology: chronology('op-chat', at) },
        { id: 'turn-op-chat', role: 'assistant', segments: [text('a-1-t', 'Starting the production build first.')], chronology: chronology('op-chat', at) }] },
      'conv-board': { id: 'conv-board', title: 'Nightly tests', busy: true, draft: '', messages: [
        { id: 'u-2', role: 'user', segments: [text('u-2-t', 'Run the full test suite.')], chronology: chronology('op-board', at) },
        { id: 'turn-op-board', role: 'assistant', segments: [text('a-2-t', 'Running every package’s tests.')], chronology: chronology('op-board', at) }] },
    };
    begin('conv-chat', 'op-chat', 1, 'npm run build');
    begin('conv-board', 'op-board', 1, 'go test ./...');
  }

  const finishMoved = useCallback((command: Command) => {
    if (command.state !== 'moved') return;
    command.state = 'finished';
    const item = store.current[command.conversationId];
    item.messages = [...item.messages, { id: `job-result-${command.jobId}`, role: 'user', accumulatedInput: true, chronology: chronology(`wake-${command.jobId}`, Date.now()),
      segments: [{ kind: 'input-item', id: `input-${command.jobId}`, itemID: `item-${command.jobId}`, origin: 'job', segments: [text(`jr-${command.jobId}`, jobResultText(command))] }] }];
    logRef.current(`host  job result queued for the parent  job_id=${command.jobId} outcome=succeeded  (delivered once)`);
    changed();
  }, [changed]);

  const move = useCallback((command: Command) => {
    command.state = 'moved';
    replaceSegment(command, exec(command, 'done', movedResult(command)));
    const item = store.current[command.conversationId];
    // The turn carries on at once: in Chat the agent starts its next command; on the Board it finishes its reply.
    if (command.conversationId === 'conv-chat' && command.toolCallId.endsWith('-1')) {
      appendToTurn('conv-chat', command.operationId, [text('a-1-more', 'The build carries on in the background. Meanwhile, the end-to-end tests.')]);
      begin('conv-chat', command.operationId, 2, 'npm run test:e2e');
    } else if (!commands.current.some((other) => other.conversationId === command.conversationId && other.state === 'waiting')) {
      appendToTurn(command.conversationId, command.operationId, [text(`more-${command.toolCallId}`, 'That keeps running in the background; I’ll report when its result comes in.')]);
      item.busy = false;
    }
    later(FINISH_AFTER_MOVE_MS, () => finishMoved(command));
    changed();
  }, [begin, changed, finishMoved, later]);

  const client = useMemo<BackgroundCallsClient>(() => ({
    queryLiveControl: async (operationId: string) => {
      const live = Object.values(store.current).some((item) => item.busy && item.messages.some((message) => message.id === `turn-${operationId}`));
      if (!live) return { error: { code: 'ERR-ROUTE-UNAVAILABLE', message: 'live invocation owner unavailable' } };
      const waiters = commands.current.filter((command) => command.operationId === operationId && command.state === 'waiting')
        .map((command) => ({ job_id: command.jobId, job_attempt_id: `${command.jobId}-a`, waiter_id: `waiter-${command.jobId}`, revision: 1 }));
      generation.current += 1;
      return { target: { operation_id: operationId, control_generation: generation.current, foreground_waiters: waiters } };
    },
    jobsStatus: async (target: { job_id: string }) => {
      const command = commands.current.find((item) => item.jobId === target.job_id);
      return { job: { job_id: target.job_id, producer: { tool_call_id: command?.toolCallId ?? '' }, created_at: new Date(command?.startedAt ?? Date.now()).toISOString() } };
    },
    controlLive: async (input: { job_id?: string; waiter_id?: string }) => {
      await new Promise((resolve) => window.setTimeout(resolve, 400));
      const command = commands.current.find((item) => item.jobId === input.job_id);
      const mode = outcomeRef.current;
      const receipt = (outcome: string, reason: string) => logRef.current(`host  foreground command background move  tool_call_id=${command?.toolCallId} job_id=${command?.jobId} outcome=${outcome} reason=${reason} command_elapsed_ms=${command ? Date.now() - command.startedAt : 0}`);
      if (mode === 'unconfirmed') { receipt('unsettled', 'reply lost'); throw { code: 'reply-timeout', message: 'No correlated host reply arrived before the deadline.' }; }
      if (command === undefined || command.state !== 'waiting' || mode === 'already_finished') {
        if (command?.state === 'waiting') { command.state = 'finished'; replaceSegment(command, exec(command, 'done', finishedResult(command))); changed(); }
        receipt('already_done', 'job_completed_before_detach');
        return { command: { state: 'already_done', result: { reason: 'job_completed_before_detach', disposition: 'already_ended', no_effect: true } } };
      }
      if (mode === 'already_stopping') { receipt('already_done', 'cancel_before_detach'); return { command: { state: 'already_done', result: { reason: 'cancel_before_detach', disposition: 'already_stopping', no_effect: true } } }; }
      if (mode === 'time_limit_first') {
        // The deadline was recorded first: the job is stopped and nothing is moved.
        command.state = 'stopped'; replaceSegment(command, exec(command, 'error', undefined, 'Stopped at its time limit.')); changed();
        receipt('already_done', 'execution_deadline_before_detach');
        return { command: { state: 'already_done', result: { reason: 'execution_deadline_before_detach', disposition: 'already_stopping', no_effect: true } } };
      }
      move(command);
      receipt('detached', 'transfer_receipt_observed');
      return { command: { state: 'detached', result: { reason: 'transfer_receipt_observed', disposition: 'acted' } } };
    },
    uiEvent: async (event: { level: string; event: string; conversation_id?: string; operation_id?: string; fields?: Record<string, unknown> }) => {
      logRef.current(`ui    ${event.level} ${event.event}  conversation=${event.conversation_id ?? '-'} op=${event.operation_id ?? '-'}  ${JSON.stringify(event.fields ?? {})}`);
      return {};
    },
    subscribeEvents: (listener: (event: { schema_version: string; correlation_id: string; payload: Record<string, unknown> }) => void) => {
      listeners.current.add(listener); return () => { listeners.current.delete(listener); };
    },
  }) as unknown as BackgroundCallsClient, [changed, move]);

  const stop = useCallback((conversationId: string) => {
    const item = store.current[conversationId];
    let kept = 0;
    for (const command of commands.current.filter((other) => other.conversationId === conversationId)) {
      if (command.state === 'waiting') { command.state = 'stopped'; replaceSegment(command, exec(command, 'error', undefined, 'Stopped: the turn was stopped while this command ran.')); }
      if (command.state === 'moved') kept += 1;
    }
    item.busy = false;
    logRef.current(`ui    info composer.stop  conversation=${conversationId}  the turn ends; ${kept} command(s) moved to the background keep running`);
    changed();
  }, [changed]);
  const finishNow = useCallback(() => { for (const command of commands.current) finishMoved(command); }, [finishMoved]);
  const setDraft = useCallback((conversationId: string, draft: string) => { store.current[conversationId].draft = draft; changed(); }, [changed]);
  const conversations = useMemo(() => Object.fromEntries(Object.values(store.current).map((item) => [item.id, { ...item, messages: [...item.messages] }])), [version]);
  return { conversations, client, stop, finishNow, setDraft, outcome, setOutcome };
}
