import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useId, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { GeneralPatch } from '../bridge/generated/configGeneral.gen';
import { adminErrorText } from './adminErrorText';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';

/** Write-only credential: recovery observes presence, never the secret. */
export function WebSearchKeyCard({ client, visible = true }: {
  readonly client: HostClient; readonly visible?: boolean;
}) {
  const id = useId();
  const [configured, setConfigured] = useState<boolean | null>(null);
  const [fallback, setFallback] = useState(false);
  const [key, setKey] = useState('');
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const controller = useRef<PushedReadController | null>(null);
  const current = useRef({ client, visible });
  current.current = { client, visible };
  const draft = useRef('');
  const draftGeneration = useRef(0);
  const pending = useRef(false);
  const commandGeneration = useRef(0);

  useLayoutEffect(() => {
    const owner = createPushedReadController(client, 'config', async guard => {
      try {
        const view = await client.readConfig();
        guard.check();
        setConfigured(previous => guard.isCurrent()
          ? view.general.web_search_brave_key_configured : previous);
        setFallback(previous => guard.isCurrent()
          ? view.general.web_search_duckduckgo_fallback : previous);
        setReadError(previous => guard.isCurrent() ? null : previous);
        console.info('admin.web-search-key.read', {
          reader: 'admin.web-search-key', epoch: guard.epoch, cause: 'config-read-complete',
        });
      } catch (cause) {
        if (guard.isCurrent()) {
          console.warn('admin.web-search-key.read_failed', {
            reader: 'admin.web-search-key', epoch: guard.epoch,
            cause: cause instanceof ReadInvalidated ? 'superseded' : 'config-read-failed',
          });
          setReadError(previous => guard.isCurrent()
            ? adminErrorText(cause, 'The web search key state could not be read. Refresh to retry.') : previous);
        }
        throw cause;
      }
    }, { isCurrent: () => current.current.client === client && current.current.visible });
    controller.current = owner;
    const changed = () => { void owner.refresh().catch(() => undefined); };
    window.addEventListener('gormlin.config.changed', changed);
    return () => {
      commandGeneration.current++;
      owner.dispose();
      window.removeEventListener('gormlin.config.changed', changed);
      if (controller.current === owner) controller.current = null;
    };
  }, [client]);

  const refresh = useCallback((_epoch: number, context: RecoveryContext) => {
    return controller.current?.refresh(context) ?? Promise.reject(new ReadInvalidated());
  }, []);
  const invalidate = useCallback(() => {
    commandGeneration.current++;
    controller.current?.invalidate();
  }, []);
  usePaneRecoveryReader({ id: 'admin.web-search-key', refresh, invalidate, visible });
  useLayoutEffect(() => {
    if (!visible) invalidate();
    else {
      setBusy(previous => current.current.client === client && current.current.visible ? pending.current : previous);
      void controller.current?.refresh().catch(() => undefined);
    }
  }, [client, visible, invalidate]);

  const apply = async (general: GeneralPatch, done: string) => {
    if (pending.current || !visible) return;
    const owner = controller.current, generation = commandGeneration.current;
    if (!owner) return;
    const submittedDraft = draft.current, submittedDraftGeneration = draftGeneration.current;
    const isCurrent = () => controller.current === owner && current.current.client === client
      && current.current.visible && commandGeneration.current === generation;
    pending.current = true;
    setBusy(true); setError(null); setStatus(null);
    try {
      const receipt = await client.applyConfig({ patch: { general } });
      if (!isCurrent()) return;
      if (receipt.outcome !== 'applied') {
        setError(previous => isCurrent()
          ? (receipt.message || receipt.outcome) : previous);
        console.warn('admin.web-search-key.apply_failed', {
          reader: 'admin.web-search-key', cause: 'config-apply-refused',
        });
        return;
      }
      // Only this confirmed key command may clear its unchanged submitted draft.
      if (general.web_search_brave_key !== undefined && draft.current === submittedDraft && draftGeneration.current === submittedDraftGeneration) {
        draft.current = '';
        setKey(previous => isCurrent() && draftGeneration.current === submittedDraftGeneration ? '' : previous);
      }
      setStatus(previous => isCurrent() ? done : previous);
      try {
        await owner.refresh();
      } catch (cause) {
        if (!(cause instanceof ReadInvalidated) && isCurrent()) setReadError(previous => isCurrent()
          ? `The change was applied, but readback failed: ${adminErrorText(cause, 'the saved state could not be read.')}` : previous);
      }
    } catch (cause) {
      if (isCurrent()) {
        setError(previous => isCurrent()
          ? `The change could not be confirmed. ${adminErrorText(cause, 'Refresh to see what is saved; do not assume it failed.')}` : previous);
        console.warn('admin.web-search-key.apply_failed', {
          reader: 'admin.web-search-key', cause: 'config-apply-unconfirmed',
        });
      }
    } finally {
      // Pending admission belongs to this command even if presentation was hidden.
      pending.current = false;
      setBusy(previous => controller.current === owner && current.current.client === client
        && current.current.visible ? pending.current : previous);
    }
  };

  return <section className="adminRuntime__card" aria-labelledby={`${id}-title`}>
    <h2 id={`${id}-title`}>Web search (Brave)</h2>
    <p title="The web_search tool uses a Brave Search API key. It is kept in the credential store and is never shown again. The BRAVE_API_KEY environment variable is used only when no key is saved here.">A Brave key for <code>web_search</code>. Never shown again.</p>
    <p role="status">{configured === null ? 'Reading…' : configured ? 'A Brave key is saved.' : 'No Brave key is saved.'}</p>
    <form className="adminRuntime__inlineForm" onSubmit={(event) => { event.preventDefault(); if (key !== '') void apply({ web_search_brave_key: key }, 'Brave key saved. The next web search uses it.'); }}>
      <label htmlFor={`${id}-key`}>{configured ? 'Replace Brave API key' : 'Brave API key'}</label>
      <input id={`${id}-key`} type="password" autoComplete="off" spellCheck={false} value={key}
        onChange={(event) => {
          draftGeneration.current++;
          draft.current = event.target.value; setKey(event.target.value); setStatus(null);
        }} disabled={busy || configured === null} />
      <button type="submit" disabled={busy || key === '' || configured === null} title={key === '' ? 'Type a key first.' : undefined}>{busy ? 'Saving…' : 'Save key'}</button>
      <button type="button" disabled={busy || key === ''} onClick={() => {
        draftGeneration.current++;
        draft.current = ''; setKey(''); setStatus(null); setError(null);
      }}>Discard typed key</button>
      {configured && <button type="button" disabled={busy} onClick={() => { if (window.confirm(fallback ? 'Remove the saved Brave key? web_search then uses DuckDuckGo unless BRAVE_API_KEY is set.' : 'Remove the saved Brave key? web_search stops working unless BRAVE_API_KEY is set.')) void apply({ web_search_brave_key: '' }, 'Brave key removed.'); }}>Remove key</button>}
      <button type="button" disabled={busy || !visible} onClick={() => { void controller.current?.refresh().catch(() => undefined); }}>Refresh</button>
    </form>
    <p><label><input type="checkbox" checked={fallback} disabled={busy || configured === null} onChange={(event) => {
      const on = event.target.checked;
      void apply({ web_search_duckduckgo_fallback: on }, on ? "Saved. The next search Brave can't answer uses DuckDuckGo." : 'Saved. Web search uses only Brave.');
    }} /> Use DuckDuckGo when Brave can&apos;t answer</label></p>
    <p>For example when the Brave quota is used up or no key is saved. The result says why Brave didn&apos;t answer.</p>
    {status && !error && <p role="status">{status}</p>}
    {error && <p role="alert" className="adminRuntime__notice"><CodedMessage text={error} /></p>}
    {readError && <p role="alert" className="adminRuntime__notice"><CodedMessage text={readError} /></p>}
  </section>;
}
