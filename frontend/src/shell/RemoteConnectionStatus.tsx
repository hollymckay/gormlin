import { useEffect, useSyncExternalStore } from 'react';
import { browserRuntime, restartBrowserConnection } from '../bridge/browserRuntime';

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
  if (state.phase === 'ready') return null;
  // The cause of a drop is in the page console and, once connected, in the host log (bridge.socket.drop).
  const message = state.phase === 'connecting' ? 'Connecting to Gormlin...'
    : state.action === 'sign-in' ? 'Sign-in is required to reconnect.'
      : state.action === 'retry' ? 'The connection to Gormlin was lost. Press Retry to connect again.'
        : 'The connection to Gormlin was lost. Trying to connect again.';
  return <div role={state.phase === 'offline' ? 'alert' : 'status'} className="remote-connection-status">
    <span>{message}</span>
    {state.phase === 'offline' && <button type="button" onClick={() => restartBrowserConnection('Retry button',
      `pressed while the connection was down${state.cause ? `: ${state.cause}` : ''}`)}>Retry</button>}
  </div>;
}
