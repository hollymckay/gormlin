import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import type { LiveControlClient, LiveControlInput } from '../bridge/liveControlClient';
import type { LiveControlResult, LiveControlTarget } from '../bridge/generated/liveControl.gen';
import StatusIndicator from '../primitives/status-indicator/StatusIndicator';
import { reasonText } from '../control-plane/reasonText';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { stateFor } from '../state-vocab';
import './liveWorkerControls.css';

export interface LiveWorkerControlsProps { readonly client: LiveControlClient; readonly operationId: string; readonly label?: string; readonly terminal?: boolean }
type View = { operation: string; target?: LiveControlTarget; liveError?: string; refreshing: boolean };
type Outcome = { action: string; text: string };
const messageOf = (cause: unknown): string => cause instanceof Error ? cause.message
  : typeof cause === 'object' && cause !== null && 'message' in cause && typeof cause.message === 'string' ? cause.message : 'Control failed';

function outcome(action: string, result?: LiveControlResult, state?: string): string {
  if (action === 'stop' && result?.terminal_status === 'failed') return 'Ended with a failure';
  if (action === 'stop' && (result?.terminal_observed || result?.issued)) return 'Stopped';
  if (action === 'stop' && result?.local_cancellation_requested) return 'Stopping';
  if (action === 'steer' && result?.reason === 'jobs_task_over') return reasonText(result.reason);
  // The execution deadline bars the move before any writer runs. Say what
  // happened to the command, not which disposition carried the refusal: the
  // already_stopping disposition would imply the worker is being stopped.
  if (action === 'detach' && result?.reason === 'execution_deadline_before_detach') return 'Command reached its time limit and was not moved';
  switch (result?.disposition) {
    case 'nothing_running_host_starting': return 'Nothing is running yet';
    case 'already_stopping': return 'Already stopping';
    case 'already_ended': return 'Already ended';
    case 'already_background': return 'Already in background';
    case 'not_found': return 'Not found';
    case 'moved': return 'Sent. The running command went on in the background so the worker can read it now';
    case 'cut': return 'Sent. The worker\'s turn was cut and the next one starts with your text';
    case 'delivered': return 'Sent. The worker reads it at its next step';
  }
  if (state === 'already_done') return 'Already done';
  if (action === 'detach' && (result?.state === 'detached' || state === 'detached' || result?.disposition === 'acted')) return 'Detached';
  if (action === 'steer' && result?.request_handed_off) return 'Sent';
  if (result?.no_effect || state === 'refused_no_effect' || state === 'rejected' || state === 'failed') {
    if (result?.reason === 'turn_already_terminal') return 'Already ended';
    return reasonText(result?.reason || result?.disposition || state || 'control_had_no_effect');
  }
  if (result?.failure) return `Failed: ${reasonText(result.failure.message || result.failure.code)}`;
  if (state === 'interrupted') return action === 'steer' && result?.request_handed_off ? 'Sent' : 'Failed: Interrupted';
  if (state === 'queued') return 'Queued';
  if (result?.terminal_observed) return action === 'stop' ? 'Stopped' : 'Finished';
  if (result?.request_handed_off || result?.issued || result?.acknowledged) return 'Sent';
  return `Failed: ${reasonText(result?.reason || state || 'control_was_not_applied')}`;
}

function indicator(target?: LiveControlTarget) {
  if (target?.host) {
    if (['provider_request', 'host_tool_round', 'terminal_response_boundary'].includes(target.host.phase)) return stateFor('running');
    if (['accepted', 'stopping'].includes(target.host.phase)) return stateFor('pending');
    return stateFor('unavailable');
  }
  switch (target?.provider.phase) {
    case 'live': return stateFor('running');
    case 'pending_thread': case 'pending_turn': case 'stopping': return stateFor('pending');
    case 'failed': return stateFor('failed');
    case 'terminal': case 'unavailable': return stateFor('unavailable');
    case '': return stateFor('accepted');
    default: return stateFor('unavailable');
  }
}
function phaseText(target?: LiveControlTarget): string {
  if (!target) return 'Worker status unavailable';
  if (target.host) {
    const phases: Record<string, string> = { accepted: 'Starting', provider_request: 'Running', host_tool_round: 'Running tools',
      terminal_response_boundary: 'Finishing', stopping: 'Stopping', terminal: 'Finished' };
    return phases[target.host.phase] ?? 'Worker status unavailable';
  }
  const phases: Record<string, string> = { live: 'Running', pending_thread: 'Starting', pending_turn: 'Starting',
    stopping: 'Stopping', terminal: 'Finished', failed: 'Failed', unavailable: 'Unavailable' };
  return phases[target.provider.phase] ?? 'Worker status unavailable';
}

export function LiveWorkerControls({ client, operationId, label = 'Worker controls', terminal = false }: LiveWorkerControlsProps) {
  const headingId = useId(); const textId = useId();
  const epoch = useRef(0); const querySerial = useRef(0); const currentOperation = useRef(operationId); const steerPending = useRef(false); const sentSteer = useRef('');
  const [view, setView] = useState<View>({ operation: operationId, refreshing: false });
  const [text, setText] = useState(''); const [localError, setLocalError] = useState('');
  const [selectedWaiterId, setSelectedWaiterId] = useState(''); const [steering, setSteering] = useState(false);
  const [lastOutcome, setLastOutcome] = useState<Outcome | null>(null);
  currentOperation.current = operationId;
  const visible: View = view.operation === operationId ? view : { operation: operationId, refreshing: false };

  const refresh = useCallback(async () => {
    const token = epoch.current; const serial = ++querySerial.current;
    const current = () => epoch.current === token && currentOperation.current === operationId && querySerial.current === serial;
    if (!operationId) return;
    setView((old) => ({ ...(old.operation === operationId ? old : { operation: operationId }), refreshing: true }));
    try {
      const reply = await client.queryLiveControl(operationId);
      if (current()) setView((old) => ({ ...old, target: reply.error ? old.target : reply.target,
        liveError: reply.error ? `Could not read worker status: ${reply.error.message}` : undefined }));
    } catch (cause: unknown) {
      if (current()) setView((old) => ({ ...old, liveError: `Could not read worker status: ${messageOf(cause)}` }));
    } finally {
      if (current()) setView((old) => ({ ...old, refreshing: false }));
    }
  }, [client, operationId]);

  useEffect(() => {
    ++epoch.current; setText(''); setLocalError(''); setSelectedWaiterId(''); setLastOutcome(null);
    setView({ operation: operationId, refreshing: false }); steerPending.current = false; sentSteer.current = ''; setSteering(false);
    void refresh();
    return () => { ++epoch.current; ++querySerial.current; };
  }, [operationId, refresh]);

  useEffect(() => {
    if (!terminal) return;
    setView((old) => ({ ...old, target: undefined, liveError: undefined }));
    void refresh();
    // A correction still unread when the task ends stays unread; its receipt says so.
    const steer = sentSteer.current; const token = epoch.current; sentSteer.current = '';
    if (steer) void client.readLiveControl(steer).then(({ command }) => {
      if (epoch.current === token && (command?.state === 'queued' || command?.state === 'refused_no_effect'))
        setLastOutcome({ action: 'steer', text: reasonText('jobs_task_over') });
    }).catch((cause: unknown) => { if (epoch.current === token) setLocalError(`Could not read whether the worker got your correction: ${messageOf(cause)}`); });
  }, [client, refresh, terminal]);

  useEffect(() => {
    const waiters = visible.target?.foreground_waiters ?? [];
    if (!waiters.some((waiter) => waiter.waiter_id === selectedWaiterId)) setSelectedWaiterId('');
  }, [visible.target, selectedWaiterId]);

  // Controls name the live owner directly; the host receipt is retained in the log.
  const send = async (action: 'stop' | 'steer' | 'detach') => {
    if (terminal) return;
    const operation = operationId; const token = epoch.current;
    if (action === 'steer' && (text.trim() === '' || new TextEncoder().encode(text).length > 65536 || steerPending.current)) return;
    const target = visible.target;
    const selectedWaiter = target?.foreground_waiters?.find((waiter) => waiter.waiter_id === selectedWaiterId);
    if (action === 'detach' && !selectedWaiter) return;
    let commandId: string;
    try { commandId = crypto.randomUUID(); } catch { setLocalError('Could not create a control ID. No control was sent.'); return; }
    const input: LiveControlInput = { command_id: commandId, operation_id: operation, action,
      ...(action === 'steer' ? { text } : {}), ...(action === 'detach' && selectedWaiter ? { waiter_id: selectedWaiter.waiter_id, job_id: selectedWaiter.job_id } : {}) };
    if (action === 'steer') { steerPending.current = true; setSteering(true); }
    setLocalError(''); setLastOutcome({ action, text: 'Sending' });
    try {
      const reply = await client.controlLive(input);
      if (epoch.current !== token || currentOperation.current !== operation) return;
      if (reply.error) setLastOutcome({ action, text: `Failed: ${reply.error.message}` });
      else {
        const result = reply.command?.result;
        if (action === 'steer') sentSteer.current = commandId;
        if (result?.failure) reportActiveUIEvent({ level: 'warn', event: 'worker.control.failure', surface: 'jobs',
          operation_id: operation, cause: result.failure.message || result.failure.code,
          fields: { action, local_cancellation_requested: result.local_cancellation_requested, terminal_observed: result.terminal_observed } });
        setLastOutcome({ action, text: outcome(action, result, reply.command?.state) });
      }
    } catch (cause: unknown) {
      if (epoch.current === token && currentOperation.current === operation) setLastOutcome({ action, text: `Failed: ${messageOf(cause)}` });
    } finally {
      if (action === 'steer') { steerPending.current = false; if (currentOperation.current === operation) setSteering(false); }
      if (epoch.current === token && currentOperation.current === operation) void refresh();
    }
  };

  const target = terminal ? undefined : visible.target;
  const canStop = !terminal; const canSteer = !terminal && !steering;
  const waiters = target?.foreground_waiters ?? [];
  const textBytes = new TextEncoder().encode(text).length;
  return <section className="liveWorkerControls" aria-labelledby={headingId}>
    <div className="liveWorkerControls__heading"><h4 id={headingId}>{label}</h4><StatusIndicator state={indicator(target)} /></div>
    <p role="status">{terminal ? (visible.refreshing ? 'Refreshing worker status' : 'Finished') : phaseText(target)}</p>
    {visible.liveError && <p className="liveWorkerControls__notice" role="alert"><CodedMessage text={visible.liveError} /></p>}
    {localError && <p role="alert"><CodedMessage text={localError} /></p>}
    <div className="liveWorkerControls__actions">
      <button type="button" onClick={() => void refresh()} disabled={!operationId || visible.refreshing}>{visible.refreshing ? 'Refreshing…' : 'Refresh controls'}</button>
      <button type="button" onClick={() => void send('stop')} disabled={!canStop}>Request Stop</button>
      <button type="button" onClick={() => void send('detach')} disabled={terminal || !waiters.some((waiter) => waiter.waiter_id === selectedWaiterId)}>Detach selected foreground job</button>
    </div>
    <label htmlFor={`${headingId}-waiter`}>Foreground job to detach</label>
    <select id={`${headingId}-waiter`} value={selectedWaiterId} onChange={(event) => setSelectedWaiterId(event.target.value)} disabled={terminal || waiters.length === 0} title="Detach releases one selected foreground job to continue after this worker view ends.">
      <option value="">{waiters.length === 0 ? 'No foreground job' : 'Select a foreground job'}</option>
      {waiters.map((waiter, index) => <option key={waiter.waiter_id} value={waiter.waiter_id}>Foreground job {index + 1}</option>)}
    </select>
    <label htmlFor={textId}>Correct the worker now (a running command goes on in the background; an answer being written is cut)</label>
    <textarea id={textId} value={text} rows={3} maxLength={65536} onChange={(event) => setText(event.target.value)} disabled={!canSteer} />
    {canSteer && <p>{textBytes} / 65536 bytes</p>}
    <button type="button" onClick={() => void send('steer')} disabled={!canSteer || text.trim() === '' || textBytes > 65536}>Send correction</button>
    {lastOutcome && <p role="status">{lastOutcome.text}</p>}
  </section>;
}

export default LiveWorkerControls;
