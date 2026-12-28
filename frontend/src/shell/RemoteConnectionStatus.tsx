import { useEffect, useLayoutEffect, useRef, useSyncExternalStore } from 'react';
import { browserRuntime, restartBrowserConnection } from '../bridge/browserRuntime';
import { connectionEndedText } from '../bridge/reconnectController';
import { useAnnouncer } from './useAnnouncer';

const never = () => () => undefined;
/** True while the page has no connection to the app. */
export function useConnectionLost(): boolean {
  const controller = browserRuntime()?.controller;
  return useSyncExternalStore(controller?.subscribe ?? never, () => controller !== undefined && controller.snapshot().phase !== 'ready');
}

export function RemoteConnectionStatus() {
  const runtime = browserRuntime();
  if (!runtime) return null;
  return <ConnectionStatus controller={runtime.controller} />;
}

function ConnectionStatus({ controller }: { controller: NonNullable<ReturnType<typeof browserRuntime>>['controller'] }) {
  const state = useSyncExternalStore(controller.subscribe, controller.snapshot, controller.snapshot);
  useEffect(() => {
    const retryIfOffline = (event: Event) => {
      if (controller.snapshot().phase === 'offline' && controller.snapshot().action !== 'sign-in' && document.visibilityState === 'visible') {
        restartBrowserConnection('page', event.type === 'online' ? 'the device came back online while the connection was down'
          : 'the page became visible while the connection was down');
      }
    };
    window.addEventListener('online', retryIfOffline);
    document.addEventListener('visibilitychange', retryIfOffline);
    return () => { window.removeEventListener('online', retryIfOffline); document.removeEventListener('visibilitychange', retryIfOffline); };
  }, [controller]);
  const { announce } = useAnnouncer();
  const lost = state.phase !== 'ready' && state.hostIncarnation !== undefined;
  const wasLost = useRef(false);
  // The control the person came to Retry from, while Retry has the focus.
  const cameFrom = useRef<{ readonly control: HTMLElement | null }>();
  useLayoutEffect(() => {
    if (lost) { wasLost.current = true; return; }
    if (state.phase !== 'ready' || !wasLost.current) return;
    wasLost.current = false;
    announce('polite', 'Connected to Gormlin again.');
    // The line goes, and Retry with it: the person is put back where they were.
    const back = cameFrom.current?.control; cameFrom.current = undefined;
    if (back?.isConnected) back.focus();
  }, [announce, lost, state.phase]);
  if (state.phase === 'ready') return null;
  // The code a drop came with is in the page console and, once connected, in the host log (bridge.socket.drop).
  const message = state.phase === 'connecting' && !lost ? 'Connecting to Gormlin...'
    : state.action === 'sign-in' ? 'Sign-in is required to reconnect.'
      : state.action === 'retry' ? `${connectionEndedText(state.failure)} Press Retry to connect again.`
        : 'The connection to Gormlin was lost. Trying to connect again.';
  // The line and its button stay as they are from one try to the next, so the focus stays on Retry and the line is read once.
  return <div role={lost || state.phase === 'offline' ? 'alert' : 'status'} className="remote-connection-status">
    <span>{message}</span>
    {(lost || state.phase === 'offline') && <button type="button" onFocus={(event) => { cameFrom.current = { control: event.relatedTarget as HTMLElement | null }; }}
      onBlur={(event) => { if (event.relatedTarget) cameFrom.current = undefined; }} onClick={() => restartBrowserConnection('Retry button',
      `pressed while the connection was down${state.cause ? `: ${state.cause}` : ''}`)}>Retry</button>}
  </div>;
}
