import { installBrowserCrypto } from './browserCrypto';
import { createBrowserBootstrap, type BrowserBootstrap } from './browserBootstrap';
import { installPageHostClient } from './client';
import { markRecoveryStart } from './connectTiming';
import { installPageTransport } from './transport';
import { installPageConnection } from './acrossDrops';
import { ReconnectFailure, type RecoveryContext } from './reconnectController';
import { createRecoveryOwners, type Recovery } from './recoveryOwners';

let runtime: BrowserBootstrap | undefined;
let owners: ReturnType<typeof createRecoveryOwners> | undefined;
// Recoveries that started (HostReady arrived) before the app mounted and registered its recovery callback.
const waiting = new Set<() => void>();
export function browserRuntime(): BrowserBootstrap | undefined { return runtime; }
export function isBrowserView(): boolean { return runtime !== undefined; }

/** The socket opens before the app chunk loads, so a recovery can start before anyone can run it: it waits here. */
function recoveryCallback(epoch: number, context: RecoveryContext): Promise<Recovery> {
  const ready = owners?.current();
  if (ready) return Promise.resolve(ready);
  const began = performance.now();
  return new Promise<Recovery>((resolve, reject) => {
    const expired = () => context.signal.aborted || !context.isCurrent();
    const release = () => {
      waiting.delete(release); context.signal.removeEventListener('abort', give);
      const owner = owners?.current();
      if (expired() || !owner) { give(); return; }
      console.info('bridge.recovery.app_ready', { epoch, waited_ms: Math.round(performance.now() - began) });
      resolve(owner);
    };
    const give = () => {
      waiting.delete(release); context.signal.removeEventListener('abort', give);
      reject(new ReconnectFailure('transient', 'View recovery epoch expired.'));
    };
    waiting.add(release);
    context.signal.addEventListener('abort', give, { once: true });
  });
}

export function initializeBrowserRuntime(): BrowserBootstrap | undefined {
  if (runtime || (location.protocol !== 'http:' && location.protocol !== 'https:')) return runtime;
  installBrowserCrypto();
  runtime = createBrowserBootstrap({ refreshViews: async (epoch, context) => {
    const recover = await recoveryCallback(epoch, context);
    markRecoveryStart(epoch);
    return recover(epoch, context);
  } });
  installPageTransport(runtime.transport);
  installPageHostClient(runtime.client);
  installPageConnection(runtime.controller);
  const controller = runtime.controller, client = runtime.client;
  // A line logged while the socket is down (a Retry is pressed only then) would be refused unsent, so it waits for the
  // next ready connection and carries how long it waited; the page console has it at once. At most 16 wait.
  const waitingLines: { event: string; fields: Readonly<Record<string, string | number | boolean | null>>; at: number }[] = [];
  const send = (event: string, fields: Readonly<Record<string, string | number | boolean | null>>) => {
    void client.uiEvent({ level: 'info', event, surface: 'shell', fields }).catch(() => undefined); // best effort: a stop closes the socket
  };
  controller.subscribe(() => {
    if (controller.snapshot().phase !== 'ready') return;
    for (const line of waitingLines.splice(0)) send(line.event, { ...line.fields, sent_after_reconnect_ms: Math.round(performance.now() - line.at) });
  });
  owners = createRecoveryOwners({ start: () => controller.start(), stop: () => controller.stop() }, (event, fields) => {
    console.info(event, fields);
    if (controller.snapshot().phase === 'ready') send(event, fields);
    else if (waitingLines.length < 16) waitingLines.push({ event, fields, at: performance.now() });
  }, (run, ms) => { const timer = setTimeout(run, ms); return () => clearTimeout(timer); });
  return runtime;
}

/** Called from main.tsx before the app module graph loads: the socket and HostReady do not wait for the chunk. */
export function startBrowserRuntime(): BrowserBootstrap | undefined {
  const started = initializeBrowserRuntime();
  started?.controller.start();
  return started;
}

/** Close and reopen the connection on someone's request, logged with who asked and why (bridge.runtime.restart). */
export function restartBrowserConnection(who: string, cause: string): void {
  owners?.restart(who, cause); // owners exists whenever the browser runtime does (both are made together above)
}

/** who names the component in the log; its cleanup never closes a socket a newer owner is using. */
export function registerBrowserRecovery(next: Recovery, who = 'shell Layout'): () => void {
  if (!owners) return () => undefined;
  const release = owners.register(who, next);
  for (const wake of [...waiting]) wake();
  return release;
}
