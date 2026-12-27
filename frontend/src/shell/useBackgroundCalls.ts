import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { subscribeStateTopic } from '../bridge/stateTopic';
import type { ShellMessage } from './transcriptModel';
import { backgroundSentence, runningForegroundCalls, type BackgroundCall, type BackgroundPhase, type BackgroundSurface, type RunningCall } from './backgroundCallsModel';
import { elapsedSince, moveToBackground, type BackgroundCallsClient, type MoveRequest } from './backgroundCallsRun';

export interface BackgroundCallsOptions {
  readonly client: BackgroundCallsClient;
  /** Every open conversation (Chat tabs and Board panes), by id. */
  readonly conversations: Readonly<Record<string, { readonly messages: readonly ShellMessage[] }>>;
  /** The Chat tab's conversation; Ctrl+B in Chat acts on it. */
  readonly activeId: string | null;
  readonly announce: (level: 'polite' | 'assertive', text: string) => void;
  readonly openJobs: () => void;
}

export interface BackgroundCallsValue {
  /** Commands a press can move now, and whether a press is in flight, for one conversation. */
  readonly forConversation: (conversationId: string | undefined) => { readonly count: number; readonly busy: boolean };
  readonly forToolCall: (toolCallId: string) => BackgroundCall | undefined;
  readonly run: (conversationId: string, request: MoveRequest & { readonly toolCallId?: string }) => boolean;
  /** Ctrl/Cmd+B: true when focus is in a conversation that has a command to move (the key is then taken). */
  readonly fromKeyboard: (origin: EventTarget | null) => boolean;
  readonly notice: (conversationId: string | undefined) => string | null;
  readonly openJobs: () => void;
}

const NOTICE_MS = 10_000;
const REDISCOVER_GAP_MS = 500;

/**
 * "Run in background": finds the foreground commands a turn is waiting on (the
 * operation's live-control waiters, matched to their running transcript rows by
 * the job's tool call id) and moves them to the background on request. The
 * button exists only while such a command does. A waiter appears just after its
 * row, so the command-jobs push re-reads an operation with an unmatched row.
 */
export function useBackgroundCalls({ client, conversations, activeId, announce, openJobs }: BackgroundCallsOptions): BackgroundCallsValue {
  const [calls, setCalls] = useState<ReadonlyMap<string, BackgroundCall>>(new Map());
  const [notices, setNotices] = useState<ReadonlyMap<string, string>>(new Map());
  const callsRef = useRef(calls); callsRef.current = calls;
  // The ref moves with every write, so a read right after one sees it.
  const write = useCallback((update: (old: ReadonlyMap<string, BackgroundCall>) => ReadonlyMap<string, BackgroundCall>) => {
    const next = update(callsRef.current);
    if (next !== callsRef.current) { callsRef.current = next; setCalls(next); }
  }, []);
  const running = useMemo(() => Object.entries(conversations).flatMap(([id, item]) => runningForegroundCalls(id, item.messages)), [conversations]);
  const runningRef = useRef<readonly RunningCall[]>(running); runningRef.current = running;
  const runningKey = running.map((call) => `${call.operationId}:${call.toolCallId}`).sort().join('|');
  const reading = useRef(new Map<string, { again: boolean; at: number }>());
  const shown = useRef(new Set<string>());
  const activeRef = useRef(activeId); activeRef.current = activeId;
  const announceRef = useRef(announce); announceRef.current = announce;
  const openJobsRef = useRef(openJobs); openJobsRef.current = openJobs;
  const showJobs = useCallback(() => openJobsRef.current(), []);

  const mark = useCallback((toolCallId: string, phase: BackgroundPhase) => write((old) => {
    const call = old.get(toolCallId);
    if (call === undefined || call.phase === phase) return old;
    return new Map(old).set(toolCallId, { ...call, phase });
  }), [write]);

  const unmatched = useCallback((operationId: string) => runningRef.current.some((call) => call.operationId === operationId
    && !callsRef.current.has(call.toolCallId)), []);

  const discover = useCallback(async (operationId: string): Promise<void> => {
    const current = reading.current.get(operationId);
    if (current !== undefined) { current.again = true; return; }
    reading.current.set(operationId, { again: false, at: Date.now() });
    try {
      const reply = await client.queryLiveControl(operationId);
      for (const waiter of reply.target?.foreground_waiters ?? []) {
        if ([...callsRef.current.values()].some((call) => call.waiter.waiter_id === waiter.waiter_id)) continue;
        const status = await client.jobsStatus({ job_id: waiter.job_id, job_attempt_id: waiter.job_attempt_id });
        const row = runningRef.current.find((call) => call.operationId === operationId && call.toolCallId === status.job.producer.tool_call_id);
        if (row === undefined) continue;
        const call: BackgroundCall = { ...row, waiter, startedAt: status.job.created_at, phase: 'ready' };
        write((old) => old.has(row.toolCallId) ? old : new Map(old).set(row.toolCallId, call));
        if (!shown.current.has(row.toolCallId)) {
          shown.current.add(row.toolCallId);
          void client.uiEvent({ level: 'info', event: 'chat.background.shown', operation_id: operationId, conversation_id: row.conversationId,
            fields: { tool_call_id: row.toolCallId, job_id: waiter.job_id, ...elapsedSince(call.startedAt) } }).catch(() => undefined);
        }
      }
    } catch {
      // Nothing is offered; the next row change or command-jobs push reads again.
    } finally {
      const state = reading.current.get(operationId);
      reading.current.delete(operationId);
      if (state?.again && unmatched(operationId)) {
        const wait = Math.max(0, REDISCOVER_GAP_MS - (Date.now() - state.at));
        setTimeout(() => { void discover(operationId); }, wait);
      }
    }
  }, [client, unmatched, write]);

  // A row that stopped running takes its entry with it; one still unmatched is looked up.
  useEffect(() => {
    const live = new Set(runningRef.current.map((call) => call.toolCallId));
    write((old) => {
      const kept = [...old].filter(([id, call]) => live.has(id) || call.phase === 'sending');
      return kept.length === old.size ? old : new Map(kept);
    });
    for (const operationId of new Set(runningRef.current.map((call) => call.operationId))) if (unmatched(operationId)) void discover(operationId);
  }, [runningKey, discover, unmatched, write]);

  useEffect(() => subscribeStateTopic(client, 'jobs', () => {
    for (const operationId of new Set(runningRef.current.map((call) => call.operationId))) if (unmatched(operationId)) void discover(operationId);
  }), [client, discover, unmatched]);

  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  useEffect(() => () => { for (const timer of timers.current.values()) clearTimeout(timer); }, []);
  const showNotice = useCallback((conversationId: string, text: string) => {
    setNotices((old) => new Map(old).set(conversationId, text));
    clearTimeout(timers.current.get(conversationId));
    timers.current.set(conversationId, setTimeout(() => setNotices((old) => {
      const next = new Map(old); next.delete(conversationId); return next;
    }), NOTICE_MS));
  }, []);

  const inFlight = useRef(new Set<string>());
  const run = useCallback((conversationId: string, request: MoveRequest & { readonly toolCallId?: string }): boolean => {
    if (inFlight.current.has(conversationId)) return true;
    const targets = [...callsRef.current.values()].filter((call) => call.conversationId === conversationId && call.phase === 'ready'
      && (request.toolCallId === undefined || call.toolCallId === request.toolCallId));
    if (targets.length === 0) return false;
    inFlight.current.add(conversationId);
    void client.uiEvent({ level: 'info', event: 'chat.background.pressed', surface: request.surface, conversation_id: conversationId,
      operation_id: targets[0].operationId, fields: { trigger: request.trigger, count: targets.length, tool_call_id: targets[0].toolCallId, job_id: targets[0].waiter.job_id } }).catch(() => undefined);
    void moveToBackground({ client, mark }, targets, request).then((outcomes) => {
      // A preflight refusal can be temporary. As for an unconfirmed move,
      // offer it again only if a fresh read still lists the waiter.
      const refresh = new Set<string>();
      outcomes.forEach((outcome, index) => {
        if (outcome !== 'unconfirmed' && outcome !== 'not_applied') return;
        const call = targets[index];
        write((old) => { const next = new Map(old); next.delete(call.toolCallId); return next; });
        refresh.add(call.operationId);
      });
      const text = backgroundSentence(outcomes);
      announceRef.current(outcomes.includes('unconfirmed') ? 'assertive' : 'polite', text);
      showNotice(conversationId, text);
      for (const operationId of refresh) void discover(operationId);
    }).finally(() => { inFlight.current.delete(conversationId); });
    return true;
  }, [client, discover, mark, showNotice, write]);

  const fromKeyboard = useCallback((origin: EventTarget | null): boolean => {
    if (!(origin instanceof Element)) return false;
    const pane = origin.closest('[data-board-pane-conversation]')?.getAttribute('data-board-pane-conversation');
    const surface: BackgroundSurface = pane ? 'board' : 'chat';
    const conversationId = pane || (origin.closest('[data-focus-zone="chat"]') ? activeRef.current : null);
    return conversationId ? run(conversationId, { trigger: 'keyboard', surface }) : false;
  }, [run]);

  return useMemo<BackgroundCallsValue>(() => ({
    forConversation: (conversationId) => {
      const mine = [...calls.values()].filter((call) => call.conversationId === conversationId);
      return { count: mine.filter((call) => call.phase === 'ready' || call.phase === 'sending').length, busy: mine.some((call) => call.phase === 'sending') };
    },
    forToolCall: (toolCallId) => calls.get(toolCallId),
    run, fromKeyboard, openJobs: showJobs,
    notice: (conversationId) => conversationId === undefined ? null : notices.get(conversationId) ?? null,
  }), [calls, notices, run, fromKeyboard, showJobs]);
}
