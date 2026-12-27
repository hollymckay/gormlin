import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { pageHostClient } from '../bridge/client';
import { Schema } from '../bridge/schemas';
import type { BrowserControlEvent, BrowserOwnership } from './browserClient';
import type { BrowserControlAction, BrowserControlOptions } from './browserSchemas';
import { controlResultOf, initialBrowserState, stateEventOf, viewFromEvent, viewFromResult, type BrowserControlResult, type BrowserViewState } from './browserClient';
import { chromeOptionsWire } from './browserDownloadsState';
import { historyRetryError, historyStatusIsFresh } from './browserHistoryState';
import { recordDiagnosticMetadata } from '../diagnostic/metadataRing';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { isBrowserView } from '../bridge/browserRuntime';
import { secureTextReporter } from './browserSecureText';
export type { BrowserViewState } from './browserClient';
export interface BrowserControlApi {
  readonly state: BrowserViewState;
  readonly error: string;
  readonly control: (action: BrowserControlAction, url?: string, options?: BrowserControlOptions) => Promise<BrowserControlResult>;
}
function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

const latchStates = new Set(['unknown', 'saved', 'pending', 'failed']);

function normalizedOwner(owner: BrowserOwnership): BrowserOwnership {
  const revision = owner.latch_durability_revision;
  const validRevision = typeof revision === 'number' && Number.isSafeInteger(revision) && revision > 0;
  if (!validRevision || !latchStates.has(owner.latch_durability ?? '')) {
    return { ...owner, latch_durability: 'unknown', latch_durability_revision: 0 };
  }
  return owner;
}

function sameActor(left: BrowserOwnership['owner'], right: BrowserOwnership['owner']): boolean {
  if (left === null || right === null) return left === right;
  return left.operation_id === right.operation_id && left.conversation_id === right.conversation_id
    && left.standing_agent_id === right.standing_agent_id && left.host_id === right.host_id
    && left.endpoint_id === right.endpoint_id && left.attachment_id === right.attachment_id
    && left.attachment_revision === right.attachment_revision && left.accepted_at === right.accepted_at;
}

function sameOwnerIdentity(left: BrowserOwnership, right: BrowserOwnership): boolean {
  return left.revision === right.revision && left.auto_acquire === right.auto_acquire
    && sameActor(left.owner, right.owner) && sameActor(left.previous_owner, right.previous_owner)
    && left.resumable === right.resumable;
}

function mergeOwner(previous: BrowserOwnership, incomingValue: BrowserOwnership): BrowserOwnership {
  const incoming = normalizedOwner(incomingValue);
  if (incoming.revision > previous.revision) {
    if ((incoming.latch_durability_revision ?? 0) <= (previous.latch_durability_revision ?? 0)) {
      // A newer control revision with a missing or reset observation sequence
      // is still usable for control state, but cannot certify persistence.
      return { ...incoming, latch_durability: 'unknown', latch_durability_revision: 0 };
    }
    return incoming;
  }
  if (incoming.revision < previous.revision || !sameOwnerIdentity(previous, incoming)) return previous;

  const stateForward = incoming.state === previous.state
    || (previous.state === 'transition' && (incoming.state === 'human' || incoming.state === 'agent'));
  if (!stateForward) return previous;
  const previousDurabilityRevision = previous.latch_durability_revision ?? 0;
  const incomingDurabilityRevision = incoming.latch_durability_revision ?? 0;
  if (incomingDurabilityRevision > previousDurabilityRevision) return incoming;
  if (previousDurabilityRevision === 0 && incomingDurabilityRevision === 0
    && previous.state === 'transition' && (incoming.state === 'human' || incoming.state === 'agent')) {
    // Older/legacy hosts do not carry the ordering field. Accept the settled
    // control state, but never infer that its preference is durably saved.
    return { ...incoming, latch_durability: 'unknown', latch_durability_revision: 0 };
  }
  return previous;
}

/**
 * An overtaken state is older than one already applied (secure_text_seq). Its page, tabs, popups, dialogs and the
 * rest of what the host built with them stay as the newer state left them, whatever its observation revision says.
 * Only what carries its own revision, and the keyboard receipt, can still be news.
 */
function acceptState(previous: BrowserViewState, next: BrowserViewState, overtaken: boolean): BrowserViewState {
  const sameTarget = previous.target_id !== null && previous.target_id === next.target_id
    && previous.generation === next.generation;
  if (!sameTarget) {
    if (overtaken) return previous;
    if (previous.target_id !== null && next.target_id !== null && previous.generation !== null
      && next.generation !== null && next.generation < previous.generation) return previous;
    return { ...next, input_owner: normalizedOwner(next.input_owner) };
  }
  const observationFresh = previous.observation === null || (next.observation !== null
    && next.observation.revision >= previous.observation.revision);
  const inputOwner = mergeOwner(previous.input_owner, next.input_owner);
  const closeFresh = (next.close_revision ?? 0) > (previous.close_revision ?? 0);
  const close = closeFresh ? next.close : previous.close;
  const closeRevision = closeFresh ? next.close_revision : previous.close_revision;
  const ownerFresh = inputOwner !== previous.input_owner;
  const historyStatusFresh = historyStatusIsFresh(previous.history_status, next.history_status); const historyFresh = next.history_status === null ? previous.history_status === null && observationFresh : historyStatusFresh;
  if (!observationFresh && !ownerFresh && !historyStatusFresh && !closeFresh) return previous;
  const page = !observationFresh ? previous : !overtaken ? next
    : { ...previous, keyboard_shortcut: next.keyboard_shortcut ?? previous.keyboard_shortcut };
  return { ...page, input_owner: inputOwner, close, close_revision: closeRevision,
    history: historyFresh ? next.history : previous.history, history_status: historyStatusFresh ? next.history_status : previous.history_status, history_error: previous.history_error };
}
function secureTextCorrelation(): string {
  return typeof globalThis.crypto?.randomUUID === 'function'
    ? globalThis.crypto.randomUUID()
    : `secure-text-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}

/**
 * A control that outlasted the page's deadline may still finish in the host, so the line under the
 * address bar says so. pendingRequests keeps its own sentence ("No correlated host reply arrived
 * before the deadline.") for the callers that report a lost reply as an error.
 */
const controlTimeoutText = 'Gormlin has not answered yet. This may still finish.';

export function useBrowserControl(): BrowserControlApi {
  const client = useMemo(() => pageHostClient(), []);
  const mounted = useRef(true);
  const [state, setState] = useState<BrowserViewState>(initialBrowserState);
  const [error, setError] = useState('');
  // Reports when none of a secure page's text is left on screen, so the host
  // can let the window back into screen capture. A remote viewer never shows
  // the Browser stage, so it never reports for the window.
  const secureText = useMemo(() => secureTextReporter((seq) => {
    if (isBrowserView()) return;
    void client.sendRaw({ kind: 'event', schema_version: Schema.BrowserSecureText, correlation_id: secureTextCorrelation(), payload: { seq } }).catch((cause: unknown) => {
      // Unreported, the window simply stays out of screen capture until the next state.
      reportActiveUIEvent({ level: 'warn', event: 'browser.secure-text.send-failed', surface: 'browser',
        cause: cause !== null && typeof cause === 'object' && 'code' in cause && typeof cause.code === 'string' ? cause.code : 'not_reported', fields: { seq } });
    });
  }), [client]);
  useEffect(() => () => secureText.dispose(), [secureText]);
  const applyState = useCallback((next: BrowserViewState, source: 'event' | 'reply'): void => {
    // A remote viewer has no window to protect and outlives a host restart, which starts the numbers again.
    const newest = isBrowserView() ? 0 : secureText.accept(next);
    if (newest !== 0) reportActiveUIEvent({ level: 'debug', event: 'browser.state.overtaken', surface: 'browser', cause: 'older_secure_text_seq',
      fields: { source, seq: next.secure_text_seq ?? 0, newest, effect: 'page_not_applied' } });
    if (next.keyboard_shortcut) recordDiagnosticMetadata('browser.keyboard.receipt', { receipt_id: next.keyboard_shortcut.receipt_id, key: next.keyboard_shortcut.key, action: next.keyboard_shortcut.action, target_id: next.keyboard_shortcut.target_id, generation: next.keyboard_shortcut.generation, outcome: next.keyboard_shortcut.outcome, error_code: next.keyboard_shortcut.error_code ?? null });
    setState((previous) => acceptState(previous, next, newest !== 0));
  }, [secureText]);
  useEffect(() => client.subscribeEvents((event) => {
    if (event.schema_version !== Schema.BrowserState) return;
    const next = viewFromEvent(stateEventOf(event.payload));
    applyState(next, 'event');
    // The state republishes the host's navigation receipt for the tab it shows. A tab that has
    // navigated is an answer, so a timed-out control's line has nothing left to wait for.
    const receipt = next.navigation;
    if (receipt !== null && receipt.target_id === next.target_id && receipt.generation === next.generation) {
      setError((current) => current === controlTimeoutText ? '' : current);
    }
  }), [applyState, client]);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; }; }, []);
  /** Applies one control reply to the view. A reply only ever arrives for a request this hook made. */
  const applyReply = useCallback((result: BrowserControlResult, correlation_id: string): void => {
    recordDiagnosticMetadata('browser.control.reply', {
      correlation_id, matched: true,
      action: result.action ?? null, outcome: result.outcome ?? null,
      observation_revision: result.observation?.revision ?? null, document_revision: result.observation?.document_revision ?? null,
    });
    const owner = result.input_owner;
    setState((previous) => result.target_id === previous.target_id && result.generation === previous.generation
      ? { ...previous, input_owner: mergeOwner(previous.input_owner, owner) } : previous);
    const historyStatus = result.history_status, isHistoryRetry = result.action === 'retry_history';
    const history = result.history ?? [];
    const retryFailed = result.outcome === 'rejected' || Boolean(result.error); const retryError = retryFailed && !(result.error_code === 'history_retry_failed' && (historyStatus.read_error || historyStatus.write_error)) ? historyRetryError(result.error_code, result.error) : '';
    setState((previous) => {
      if (result.target_id !== previous.target_id || result.generation !== previous.generation || !historyStatusIsFresh(previous.history_status, historyStatus)) return previous;
      return { ...previous, history_status: historyStatus, history, ...(isHistoryRetry ? { history_error: retryError } : {}) };
    });
    if (result.action === 'state') applyState(viewFromResult(result), 'reply');
  }, [applyState]);
  /** One control request: the page client owns the correlation, the reply schema and the deadline. */
  const call = useCallback(async (payload: BrowserControlEvent): Promise<BrowserControlResult> => {
    let correlation_id: string | null = null;
    try {
      const result = controlResultOf(await client.request('command', Schema.BrowserControl, { ...payload }, [Schema.BrowserControl], 10_000, (id) => {
        correlation_id = id;
        recordDiagnosticMetadata('browser.control.send', { kind: 'command', correlation_id: id, action: payload.action, tab_id: payload.tab_id ?? null });
      }));
      if (mounted.current && correlation_id !== null) applyReply(result, correlation_id);
      return result;
    } catch (cause: unknown) {
      const code = typeof cause === 'object' && cause !== null && 'code' in cause && typeof cause.code === 'string' ? cause.code : 'unclassified';
      reportActiveUIEvent({ level: 'warn', event: 'browser.control.failed', surface: 'browser', cause: code, fields: { correlation_id, action: payload.action } });
      const text = typeof cause === 'object' && cause !== null && 'message' in cause && typeof cause.message === 'string' ? cause.message : '';
      const wording = code === 'reply-timeout' ? controlTimeoutText : text || 'Browser control failed';
      throw Object.assign(new Error(wording), { code, correlation_id, schema_version: Schema.BrowserControl });
    }
  }, [applyReply, client]);
  useEffect(() => {
    call({ action: 'state' }).catch(() => undefined);
  }, [call]);
  // A control names no browser target: the host acts on the tab showing when it arrives (gormlin:189).
  const control = useCallback(async (action: BrowserControlAction, url?: string, options?: BrowserControlOptions): Promise<BrowserControlResult> => {
    const answerAction = action === 'record_answer_ref' || action === 'close_answer_ref' || action === 'save_answer_palace' || action === 'answer_palace_state'
      || action === 'prepare_answer_prime' || action === 'answer_prime_state';
    const target_id = state.target_id; const generation = state.generation;
    const payload: BrowserControlEvent = action === 'stop' ? { action } : { action,
    ...(action === 'navigate' || action === 'new_tab' || action === 'new_secure_tab' || action === 'bookmark_remove' || action === 'history_remove' ? { url: url ?? '' } : {}),
      ...(options?.tab_id === undefined ? {} : { tab_id: options.tab_id }),
      ...(options?.agent_readable === undefined ? {} : { agent_readable: options.agent_readable }),
      ...(options?.block_popups_in_private_tabs === undefined ? {} : { block_popups_in_private_tabs: options.block_popups_in_private_tabs }),
      ...(options?.pinned === undefined ? {} : { pinned: options.pinned }), ...(options?.to_index === undefined ? {} : { to_index: options.to_index }),
      ...(options?.answer_id === undefined ? {} : { answer_id: options.answer_id }),
      ...(options?.conversation_id === undefined ? {} : { conversation_id: options.conversation_id }),
      ...(options?.request_id === undefined ? {} : { request_id: options.request_id }),
      ...(options?.request_revision === undefined ? {} : { request_revision: options.request_revision }),
      ...(options?.session_save_revision === undefined ? {} : { session_save_revision: options.session_save_revision }),
      ...(options?.secure_session_generation === undefined ? {} : { secure_session_generation: options.secure_session_generation }),
      ...(options?.text === undefined ? {} : { text: options.text }),
      ...(options?.operation_id === undefined ? {} : { operation_id: options.operation_id }),
      ...(options?.observed_url === undefined ? {} : { observed_url: options.observed_url }),
      ...(options?.answer_state === undefined ? {} : { answer_state: options.answer_state }), ...chromeOptionsWire(options) };
    try {
      const result = await call(payload);
      if (action !== 'retry_history' && !answerAction) {
        if (result.outcome === 'rejected' || result.error) setError(result.error ?? result.error_code ?? 'Browser control rejected');
        else setError('');
      }
      return result;
    } catch (cause: unknown) {
      const message = cause instanceof Error ? cause.message : 'Browser control failed';
      if (action === 'retry_history') setState((previous) => previous.target_id === target_id && previous.generation === generation ? { ...previous, history_error: message } : previous);
      else if (!answerAction) setError(message);
      throw cause;
    }
  }, [state.generation, state.target_id, call]);
  return { state, error, control }; }
export default useBrowserControl;
