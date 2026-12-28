import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { MS365Status } from '../bridge/ms365Client';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import { adminErrorText } from './adminErrorText';
import { errorCodeOf, reportConfigItemSave } from './configItemSaveEvent';
import { teamsServerItem } from './ms365ServerPatch';
import './MCPServersSettings.css';

const stateText: Record<string, string> = {
  not_installed: 'Not connected', not_configured: 'Not connected', signed_out: 'Signed out',
  signing_in: 'Waiting for the browser sign-in', signed_in: 'Signed in', error: 'Error',
};

/**
 * Microsoft 365 is one sign-in (project lead, 2026-11-10): no application ID, no tenant field, no admin
 * checklist. Sign in installs the pinned server on first use, saves its MCP entry and opens the
 * system browser for SSO with the server's own built-in application.
 */
export function Ms365TeamsPanel({ client, visible = true }: {
  readonly client: HostClient; readonly visible?: boolean;
}) {
  const [status, setStatus] = useState<MS365Status | null>(null);
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const owner = useRef(0);
  const shown = useRef(visible);
  const reader = useRef<PushedReadController | null>(null);
  // Command evidence is independent of status observations and reader invalidation.
  const commandFailure = useRef<unknown>(null);
  const commandBusy = useRef(false);
  useLayoutEffect(() => {
    const generation = ++owner.current;
    const current = () => owner.current === generation;
    const controller = createPushedReadController(client, 'ms365', async guard => {
      const started = Date.now();
      try {
        const next = await client.ms365Status();
        guard.check();
        setStatus(old => guard.isCurrent() ? next : old);
        setReadError(old => guard.isCurrent() ? null : old);
        setNote(old => guard.isCurrent() && next.state !== 'signing_in'
          && old?.startsWith('Your system browser') ? null : old);
      } catch (cause) {
        if (guard.isCurrent()) {
          setReadError(old => guard.isCurrent() ? adminErrorText(cause, 'Could not refresh Microsoft 365 status.') : old);
          console.warn('admin.ms365.read_failed', { reader: 'admin.ms365', epoch: guard.epoch,
            operation: 'ms365Status', elapsedMs: Date.now() - started, cause: 'status-read-failed' });
        }
        throw cause;
      }
    }, { initialRead: false, isCurrent: () => current() && shown.current });
    reader.current = controller;

    return () => { owner.current++; controller.dispose(); reader.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    shown.current = visible;
    if (!visible) reader.current?.invalidate();
    else void reader.current?.refresh().catch(() => undefined);
  }, [client, visible]);
  const refresh = useCallback(async (epoch: number, context: RecoveryContext) => {
    if (epoch !== context.epoch || !reader.current) throw new ReadInvalidated();
    await reader.current.refresh(context);
  }, []);
  const invalidate = useCallback(() => { reader.current?.invalidate(); }, []);
  usePaneRecoveryReader({ id: 'admin.ms365', refresh, invalidate, visible });
  const run = async (label: string, work: (current: () => boolean) => Promise<void>) => {
    if (commandBusy.current) return;
    commandBusy.current = true;
    const generation = owner.current;
    const current = () => owner.current === generation;
    commandFailure.current = null;
    setBusy(true); setError(null); setNote(label);
    try { await work(current); }
    catch (cause) {
      if (current()) {
        commandFailure.current = cause;
        setError(old => current() ? adminErrorText(cause, 'Microsoft 365 operation failed.') : old);
        setNote(old => current() ? null : old);
        console.warn('admin.ms365.command_failed', { reader: 'admin.ms365',
          cause: 'command-failed', outcome: 'not-inferred-from-status' });
      }
    } finally {
      // Hide/recovery invalidation must not strand the command's busy state.
      commandBusy.current = false;
      if (current()) setBusy(old => current() ? false : old);
    }
  };
  const saveServer = async (server: MS365Status['server']) => {
    // Only the ms365 entry is sent; the read just picks add or edit for it.
    const item = teamsServerItem((await client.readConfig()).mcp_servers, server);
    const commandId = crypto.randomUUID(); const startedAt = performance.now();
    const receipt = await client.applyConfig({ command_id: commandId, patch: { mcp_server: item } }).catch((cause: unknown) => {
      reportConfigItemSave(client, { kind: 'mcp_server', op: item.op, itemId: item.name, outcome: 'failed', startedAt, commandId,
        errorCode: errorCodeOf(cause), cause: adminErrorText(cause, 'no answer') });
      throw cause;
    });
    const applied = receipt.outcome === 'applied';
    reportConfigItemSave(client, { kind: 'mcp_server', op: item.op, itemId: item.name, outcome: applied ? 'applied' : 'rejected', startedAt, commandId,
      errorCode: receipt.error_code, cause: applied ? undefined : receipt.message || receipt.outcome,
      revisionBefore: receipt.observed_revision, revisionAfter: receipt.resulting_revision });
    if (!applied) throw new Error(receipt.message || receipt.outcome);
  };
  const state = status?.state ?? 'not_installed';
  const connected = Boolean(status?.installed) && state !== 'not_configured';
  const signIn = () => run(connected ? 'Starting the browser sign-in...' : 'Installing the Microsoft 365 server, then starting the browser sign-in...', async current => {
    // Every sign-in configures first: it installs on first use and takes the tenant the host resolves.
    const configured = await client.ms365Action({ action: 'configure', client_id: '', tenant_id: '' });
    if (current()) setStatus(old => current() ? configured : old);
    await saveServer(configured.server);
    const next = await client.ms365Action({ action: 'sign_in' });
    if (current()) {
      setStatus(old => current() ? next : old);
      setNote(old => current() ? 'Your system browser opens for the Microsoft sign-in; finish it there.' : old);
    }
  });
  const act = (action: 'sign_out' | 'verify', label: string) => run(label, async current => {
    const next = await client.ms365Action({ action });
    if (current()) setStatus(old => current() ? next : old);
    if (action === 'verify' && next.state === 'signed_in') { await client.mcpControl({ action: 'reconnect', server_name: 'ms365' }); }
    if (current()) setNote(old => current() ? null : old);
  });
  return <section className="mcpServers" aria-labelledby="ms365-heading">
    <header><h2 id="ms365-heading">Microsoft 365</h2>
      <p title="Mail, calendar, files, Teams and the rest of Microsoft 365 for your agents, reading and writing as you. Sign in once in your system browser with your work account. Gormlin never reads or logs tokens.">Agents use your Microsoft 365 account after one sign-in.</p></header>
    <p>One-time approval covers new mail and new calendar invitations whose addresses and details can be shown. A different From mailbox on new mail is shown for approval. If the launch, account or tool schema cannot be verified, those actions are marked unreviewed and are not sent. Replies, forwards, draft sends, Teams messages, and other Microsoft 365 actions are not covered by this approval.</p>
    <div className="mcpServers__runtime"><strong>{stateText[state] ?? state}{status?.account ? ` as ${status.account}` : ''}</strong>
      {status?.cause && <span role="alert" className="mcpServers__error">{status.cause}</span>}</div>
    {state === 'signing_in' && <p>Take the time you need. The sign-in waits until you finish or cancel it. If you closed the browser page, cancel it and sign in again.</p>}
    <div className="mcpServers__actions">
      <button disabled={busy || state === 'signing_in' || state === 'signed_in'} type="button" className="mcpServers__primary" onClick={() => void signIn()}>Sign in to Microsoft 365</button>
      <button disabled={busy || !connected} type="button" onClick={() => void act('sign_out', 'Signing out...')}>{state === 'signing_in' ? 'Cancel sign-in' : 'Sign out'}</button>
      <button disabled={busy || !connected || state === 'signing_in'} type="button" onClick={() => void act('verify', 'Checking the sign-in...')}>Check sign-in</button>
    </div>
    {readError && <p role="alert" className="mcpServers__error">{readError}</p>}
    {error && <p role="alert" className="mcpServers__error"><CodedMessage text={error} /></p>}{note && <p role="status">{note}</p>}
  </section>;
}
