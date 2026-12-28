import { CodedMessage } from '../shell/CodedMessage';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { SecureBrowsingView, SessionView } from '../bridge/secureBrowsingClient';
import { adminErrorText } from './adminErrorText';
import { SecureBrowsingReach, reachDrafts, reachRules, type ReachDraft } from './SecureBrowsingReach';
import './secureBrowsing.css';

interface Draft {
  readonly issuer: string; readonly clientId: string; readonly reach: ReachDraft[];
  // This protocol has no revision token; retain the original settings observation.
  readonly base: SecureBrowsingView['settings'];
}

const draftOf = (view: SecureBrowsingView): Draft =>
  ({ issuer: view.settings.sso.issuer, clientId: view.settings.sso.client_id, reach: reachDrafts(view.settings.reach), base: view.settings });

const stateText: Record<SessionView['state'], string> = {
  not_configured: 'SSO is not configured. Secure tabs open any site until an issuer and client ID are saved.',
  config_invalid: 'The saved settings are invalid, so secure tabs reach nothing until they are fixed.',
  signed_out: 'Signed out. Secure tabs reach only the sign-in pages.',
  restoring: 'Restoring the last sign-in…',
  signing_in: 'Waiting for the sign-in in the secure tab…',
  signed_in: 'Signed in.',
};

const signInBlock = (state: SessionView['state'], dirty: boolean): string | undefined =>
  state === 'not_configured' ? 'Save an issuer and client ID first.' : state === 'config_invalid' ? 'Fix the saved settings first.' : dirty ? 'Save your changes first.' : undefined;

const localTime = (iso?: string) => iso ? new Date(iso).toLocaleString() : 'Unavailable';

function Copyable({ label, value, title, help }: { readonly label: string; readonly value: string; readonly title?: string; readonly help?: string }) {
  const [copied, setCopied] = useState(false);
  return <>
  <div className="secureBrowsing__copy" title={title}><span>{label}</span><input readOnly value={value} onFocus={(event) => event.target.select()} aria-label={label} />
    <button type="button" onClick={() => { void navigator.clipboard?.writeText(value).then(() => setCopied(true), () => setCopied(false)); }}>{copied ? 'Copied' : 'Copy'}</button></div>{help && <p className="secureBrowsing__help">{help}</p>}</>;
}

/** Admin's Secure browsing page: the SSO identity provider, its registration, the sign-in and the reach policy. */
export function SecureBrowsingPanel({ client, onOpenBrowser, visible = true }: {
  readonly client: HostClient; readonly onOpenBrowser?: () => void; readonly visible?: boolean;
}) {
  const [view, setView] = useState<SecureBrowsingView | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const mounted = useRef(true);
  const controller = useRef<PushedReadController | null>(null);
  const shown = useRef(visible);
  shown.current = visible;
  useLayoutEffect(() => {
    mounted.current = true;
    const owner = createPushedReadController(client, 'secure_browsing', async guard => {
      try {
        const next = await client.secureBrowsingRead();
        guard.check();
        setView(current => guard.isCurrent() ? next : current);
        setDraft(current => guard.isCurrent() ? current ?? draftOf(next) : current);
      } catch (cause) {
        if (guard.isCurrent()) {
          console.warn('admin.secure-browsing.read_failed', { reader: 'admin.secure-browsing',
            epoch: guard.epoch, cause: cause instanceof ReadInvalidated ? 'superseded' : 'state-read-failed' });
          setError(current => guard.isCurrent()
            ? adminErrorText(cause, 'Secure browsing state could not be read.') : current);
        }
        throw cause;
      }
    }, { isCurrent: () => shown.current, initialRead: false });
    controller.current = owner;
    return () => {
      mounted.current = false; owner.dispose();
      if (controller.current === owner) controller.current = null;
    };
  }, [client]);
  const refresh = useCallback((_epoch: number, context: RecoveryContext) => {
    return controller.current?.refresh(context) ?? Promise.reject(new ReadInvalidated());
  }, []);
  const invalidate = useCallback(() => controller.current?.invalidate(), []);
  usePaneRecoveryReader({ id: 'admin.secure-browsing', refresh, invalidate, visible });
  // Initial/manual visibility demand and pushes share the required recovery drain.
  useLayoutEffect(() => {
    if (!visible) controller.current?.invalidate();
    else void controller.current?.refresh().catch(() => undefined);
  }, [client, visible]);
  const run = async (work: () => Promise<SecureBrowsingView>, done: string, resetDraft = false) => {
    setBusy(true); setError(null); setStatus(null);
    try {
      const next = await work();
      if (!mounted.current) return;
      setView(next); setStatus(done);
      if (resetDraft) setDraft(draftOf(next));
    } catch (cause) { if (mounted.current) setError(adminErrorText(cause, 'The secure browsing request failed.')); }
    finally { if (mounted.current) setBusy(false); }
  };
  const save = () => draft && run(() => client.secureBrowsingSave({ sso: { issuer: draft.issuer, client_id: draft.clientId }, reach: reachRules(draft.reach) }), 'Secure browsing settings saved. The next secure-tab navigation uses them.', true);
  const signIn = () => run(async () => { const next = await client.secureBrowsingSignIn(); onOpenBrowser?.(); return next; }, 'Sign-in opened in a secure tab. Finish it there.');
  const session = view?.session;
  const saved = draft?.base.sso;
  const dirty = Boolean(draft && saved && (draft.issuer !== saved.issuer || draft.clientId !== saved.client_id || JSON.stringify(reachRules(draft.reach)) !== JSON.stringify(draft.base.reach)));
  return <section className="adminView__section secureBrowsing" aria-labelledby="admin-secure-browsing-heading">
    <header className="adminView__pageHeader"><h1 id="admin-secure-browsing-heading">Secure browsing</h1><p title="Secure tabs keep no history, and nothing on disk except sealed cookies when single sign-on is configured. A single sign-on (SSO) sign-in decides which sites they may open.">Secure tabs store no history. With SSO they store sealed cookies.</p></header>
    {error && <p role="alert" className="secureBrowsing__error"><CodedMessage text={error} /></p>}
    {status && !error && <p role="status" className="secureBrowsing__help">{status}</p>}
    {!view || !draft ? <p className="secureBrowsing__help">Reading secure browsing state…</p> : <>
      <div className="adminRuntime__card secureBrowsing__card">
        <h2>Sign-in</h2>
        <p role="status">{stateText[session!.state]}</p>
        {session!.state === 'signed_in' && <dl>
          <dt>Name</dt><dd>{session!.name || 'Not provided'}</dd>
          <dt>Username</dt><dd>{session!.preferred_username || 'Not provided'}</dd>
          <dt>Roles</dt><dd>{session!.roles.length ? session!.roles.join(', ') : 'None assigned'}</dd>
          <dt>Token expires</dt><dd>{localTime(session!.expires_at)} (renewed automatically before then)</dd>
          <dt>Reachable sites</dt><dd>{session!.reach_origins.length ? session!.reach_origins.join(', ') : 'Only the sign-in pages'}</dd>
        </dl>}
        {session!.state === 'signing_in' && <p className="secureBrowsing__help">Take the time you need. The sign-in waits until you finish or cancel it. If you closed its tab, cancel it and sign in again.</p>}
        {session!.cause && <p className="secureBrowsing__error">Last problem: {session!.cause}</p>}
        {session!.persist_error && <p className="secureBrowsing__help">{session!.persist_error}</p>}
        <div className="secureBrowsing__actions">
          {session!.state === 'signing_in'
            ? <button type="button" disabled={busy} onClick={() => void run(() => client.secureBrowsingCancelSignIn(), 'Sign-in cancelled.')}>Cancel sign-in</button>
            : <button type="button" className="secureBrowsing__primary" disabled={busy || dirty || session!.state === 'not_configured' || session!.state === 'config_invalid'} title={signInBlock(session!.state, dirty)} onClick={() => void signIn()}>{session!.state === 'signed_in' ? 'Sign in again' : 'Sign in'}</button>}
          <button type="button" disabled={busy || (session!.state !== 'signed_in' && session!.state !== 'restoring')} title={session!.state === 'signed_in' || session!.state === 'restoring' ? undefined : 'Not signed in, so there is nothing to sign out of.'} onClick={() => void run(() => client.secureBrowsingSignOut(), 'Signed out. The sealed sign-in was removed.')}>Sign out</button>
          {dirty && <span className="secureBrowsing__help">Save your changes before signing in.</span>}
        </div>
      </div>
      <div className="adminRuntime__card secureBrowsing__card">
        <h2>Identity provider</h2>
        <p className="secureBrowsing__help" title="For Microsoft Entra ID the issuer is https://login.microsoftonline.com/<Directory (tenant) ID>/v2.0 and the client ID is the app registration's Application (client) ID.">Entra ID: tenant issuer URL and app client ID.</p>
        {view.config_error && <p role="alert" className="secureBrowsing__error">{view.config_error}</p>}
        <div className="secureBrowsing__fields">
          <label>Issuer<input value={draft.issuer} spellCheck={false} autoComplete="off" disabled={busy} placeholder="https://login.microsoftonline.com/…/v2.0" onChange={(event) => setDraft({ ...draft, issuer: event.target.value })} /></label>
          <label>Client ID<input value={draft.clientId} spellCheck={false} autoComplete="off" disabled={busy} onChange={(event) => setDraft({ ...draft, clientId: event.target.value })} /></label>
        </div>
        <h3>Register this in the identity provider</h3>
        <Copyable label="Platform" value={view.registration.platform} />
        <Copyable label="Redirect URI" value={view.registration.redirect_uri} title="The provider ignores the port of a loopback redirect, so Gormlin listens on a fresh port for each sign-in." />
        <Copyable label="Manifest key" value={view.registration.manifest_key} help="Entra: http loopback URIs go in the manifest." />
        <Copyable label="Scopes requested" value={view.registration.scopes} />
      </div>
      <div className="adminRuntime__card secureBrowsing__card">
        <SecureBrowsingReach drafts={draft.reach} disabled={busy} onChange={(reach) => setDraft({ ...draft, reach })} />
      </div>
      <div className="secureBrowsing__actions">
        <button type="button" className="secureBrowsing__primary" disabled={busy || !dirty} onClick={() => void save()}>{busy ? 'Saving…' : 'Save secure browsing settings'}</button>
        <button type="button" disabled={busy || !dirty} onClick={() => setDraft(draftOf(view))}>Discard changes</button>
      </div>
    </>}
  </section>;
}
