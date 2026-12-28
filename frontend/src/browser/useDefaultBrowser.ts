import { useCallback, useEffect, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { DefaultBrowserAction, DefaultBrowserState } from '../bridge/securityClient';
import { acrossEveryDrop } from '../bridge/acrossDrops';
import { adminErrorText } from '../admin/adminErrorText';

export interface DefaultBrowserView {
  readonly state: DefaultBrowserState | null;
  readonly error: string;
  readonly busy: boolean;
  readonly act: (action: DefaultBrowserAction) => Promise<void>;
  readonly refresh: () => Promise<void>;
}

/** Gormlin's standing as the OS's browser, read from the OS each time. The OS can change it behind our back (Windows Settings, the macOS prompt), so the view is read again whenever the window regains focus. */
export function useDefaultBrowser(client: HostClient, enabled = true): DefaultBrowserView {
  const [state, setState] = useState<DefaultBrowserState | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const run = useCallback(async (read: () => Promise<DefaultBrowserState>) => {
    setBusy(true);
    try { setState(await read()); setError(''); }
    catch (cause) { setError(adminErrorText(cause, 'The default browser state could not be read.')); }
    finally { setBusy(false); }
  }, []);
  const refresh = useCallback(() => run(() => acrossEveryDrop(() => client.defaultBrowser())), [client, run]);
  const act = useCallback((action: DefaultBrowserAction) => run(() => client.defaultBrowserAction(action)), [client, run]);
  useEffect(() => {
    if (!enabled) return undefined;
    void refresh();
    const onFocus = () => { void refresh(); };
    window.addEventListener('focus', onFocus);
    return () => window.removeEventListener('focus', onFocus);
  }, [enabled, refresh]);
  return { state, error, busy, act, refresh };
}

/** The sentence under the heading: what the OS reports, in plain words. */
/** Causes read "typed_code: plain words"; the row shows the words, and the code stays in the logs. */
const causeWords = (cause: string): string => cause.replace(/^[a-z_]+: /, '');

export function defaultBrowserSummary(state: DefaultBrowserState): string {
  if (!state.supported) return `Gormlin cannot be set as the default browser on this system${state.cause ? ` (${state.cause})` : ''}.`;
  if (state.is_default) return 'Gormlin is your default browser. Links you open in other apps open here, in a new tab.';
  if (!state.registered) return `Gormlin is not registered as a browser: ${causeWords(state.registration_cause || state.cause || 'the system does not list it')}`;
  const current = state.handler ? ` Your default is currently ${state.handler}.` : '';
  return `Gormlin is available as a browser but is not your default.${current}${state.cause ? ` Note: ${state.cause}` : ''}`;
}

/** What the last action did, in plain words; empty for a plain read. */
export function defaultBrowserOutcome(state: DefaultBrowserState): string {
  switch (state.outcome) {
    case 'settings_opened': return 'Windows Settings is open. Choose Gormlin there; this updates when you come back.';
    case 'requested': return 'Your Mac is asking you to confirm. Approve it, then this updates.';
    case 'set': return 'Done. Gormlin is now your default browser.';
    case 'already_default': return 'Gormlin already is your default browser.';
    case 'failed': return `The change failed: ${state.cause}`;
    default: return '';
  }
}
