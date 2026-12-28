import { useEffect, useId, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossEveryDrop, commandAcrossDrops, NoLongerWanted } from '../bridge/acrossDrops';
import type { ProviderAccountAction } from '../bridge/generated/providers.gen';
import { providerKeyGuidance } from '../providers/providerKeyGuidance';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { publishRouteModelInventory } from '../bridge/routeModelInventoryEvents';
import { adminErrorText } from './adminErrorText';
import { enrollmentFailureLine } from './providerAddAccount';
import { accountReceiptLines, type AccountSource } from './providerAccountSource';
import type { ProviderAccountRow } from './providerAccounts';

/*
 * One account's changes, in the project lead's Save model: choose what to change, then
 * Save. Disable keeps everything and stops billing the account; Remove deletes
 * it from Gormlin; Replace key puts a different key on the same account, payer
 * lane and models. Sign in (Codex) opens Codex's own login against this
 * account's own sign-in home - the operator signs in there.
 */

type Choice = '' | ProviderAccountAction;

export function ProviderAccountActions({ client, row, source, onChanged, onSignedIn }: {
  readonly client: HostClient; readonly row: ProviderAccountRow; readonly source: AccountSource;
  readonly onChanged: () => Promise<unknown>; readonly onSignedIn: () => Promise<unknown>;
}) {
  const id = useId();
  const [choice, setChoice] = useState<Choice>('');
  const [key, setKey] = useState('');
  const [busy, setBusy] = useState(false);
  const [lines, setLines] = useState<readonly string[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [signIn, setSignIn] = useState<string | null>(null);
  const guidance = source.keyGuidance ? providerKeyGuidance[source.keyGuidance] : undefined;
  const enabled = row.account.enabled;
  const canSave = choice !== '' && !busy && (choice !== 'replace_key' || key.trim().length > 0);

  const save = async () => {
    if (!canSave) return;
    setBusy(true); setError(null); setLines([]);
    try {
      const reply = await client.updateProviderAccount({ accountID: row.account.account_id, action: choice,
        ...(choice === 'replace_key' ? { secret: key } : {}) });
      setKey(''); setChoice('');
      setLines(accountReceiptLines(reply));
      await onChanged();
    } catch (cause) {
      setError(adminErrorText(cause, 'The account change was not applied.'));
    } finally { setBusy(false); }
  };

  // A ChatGPT sign-in waits as long as the person needs, so its button stays usable: pressing it again opens a new
  // page, the host ends the earlier attempt, and only the newest attempt reports here, or is sent again after a drop.
  const attempt = useRef<{ readonly id: string; readonly stop: AbortController }>();
  useEffect(() => () => attempt.current?.stop.abort(), []);
  const [waiting, setWaiting] = useState(false);
  // The host answers the sign-in itself with how it ended: cancelled, or saved a moment before the cancel arrived.
  const cut = useRef(false);
  // A failed model list outlives the sign-in that caused it, so read it again; a new failure is said on the account line.
  const readModelsAgain = async () => {
    for (const { route } of row.routes.filter((item) => item.route.enabled)) {
      const models = await client.listSourceModels({ command_id: crypto.randomUUID(), account_id: row.account.account_id,
        route_instance_id: route.route_instance_id, force: true }).catch(() => undefined);
      if (models?.inventory_observed) publishRouteModelInventory(models);
    }
    await onSignedIn();
  };
  const cancelSignIn = () => {
    const running = attempt.current;
    if (!running) return;
    running.stop.abort(); setSignIn('Cancelling the sign-in.');
    void acrossEveryDrop(() => client.cancelProviderRouteEnrollment(running.id)).then(async (reply) => {
      // Cancelled while the connection was down: the sign-in's own answer did not come, so the answer to the cancel says it.
      if (running !== attempt.current || !cut.current) return;
      if (reply.status === 'applied') { setSignIn('You were signed in before you cancelled. The account is ready.'); await readModelsAgain(); }
      else setSignIn(reply.status === 'requested' ? 'The sign-in is being cancelled.' : 'Cancelled. The account was not signed in again.');
    }).catch((cause: unknown) => setError(adminErrorText(cause, 'The sign-in could not be cancelled.')));
  };
  const launchSignIn = async () => {
    const mine = { id: crypto.randomUUID(), stop: new AbortController() }; attempt.current?.stop.abort(); attempt.current = mine; cut.current = false; setWaiting(source.siwc);
    setBusy(!source.siwc); setError(null); setSignIn(source.siwc ? 'Finish in your browser, take the time you need. Press the button again for a new page.' : null);
    try {
      const reply = await commandAcrossDrops(source.siwc ? 'Continue with ChatGPT' : 'Sign in',
        () => client.launchProviderAccountSignIn(row.account.account_id, mine.id), mine.stop.signal);
      if (mine !== attempt.current) return;
      setWaiting(false);
      if (source.siwc) {
        if (reply.state !== 'signed_in') throw new Error('ChatGPT reauthorization was not confirmed.');
        setSignIn('Signed in to ChatGPT. This account keeps its chats, settings and usage.');
        await readModelsAgain();
      } else {
        setSignIn(`Codex sign-in opened for ${reply.sign_in_location}. Finish in the browser; the account picks the new sign-in up within a few seconds.`);
      }
    } catch (cause) {
      if (mine !== attempt.current) return;
      // After Cancel the host's own words are shown: they say whether it was cancelled or had failed before.
      if (cause instanceof NoLongerWanted) { cut.current = true; return; }
      if (mine.stop.signal.aborted) { setSignIn(enrollmentFailureLine(cause)); return; }
      setSignIn(null); setError(adminErrorText(cause, 'The sign-in could not be opened.'));
    } finally { if (mine === attempt.current) setWaiting(false); if (!source.siwc) setBusy(false); }
  };

  return <div className="providerAccounts__accountActions">
    {(source.codex || source.siwc) && <div className="providerAccounts__actions">
      <button type="button" disabled={busy} onClick={() => void launchSignIn()}>{source.siwc ? 'Continue with ChatGPT' : 'Sign in'}</button>
      {waiting && <button type="button" onClick={cancelSignIn}>Cancel sign-in</button>}
      {source.siwc && <a href="https://chatgpt.com/settings/usage" target="_blank" rel="noreferrer">Manage usage</a>}
      {signIn && <span role="status" className="providerAccounts__meta">{signIn}</span>}
    </div>}
    {/* Every action is visible (project lead, 2026-10-22: "actions are buried in drop down
        menus"). Choosing one only stages it; Save applies it ("Nothing should be one
        click. Everything should take hitting the save button."). */}
    <div className="providerAccounts__actions" role="group" aria-labelledby={`${id}-change`}>
      <span id={`${id}-change`} className="providerAccounts__meta">Change</span>
      {(enabled ? [['disable', 'Disable account']] : [['enable', 'Enable account']]).concat(guidance ? [['replace_key', 'Replace key']] : [], [['remove', 'Remove account']]).map(([value, label]) =>
        <button key={value} type="button" disabled={busy} aria-pressed={choice === value}
          className={`providerAccounts__choice${value === 'remove' ? ' providerAccounts__choice--danger' : ''}`}
          onClick={() => { setChoice(choice === value ? '' : value as Choice); setError(null); setLines([]); }}>{label}</button>)}
      <button type="button" className="providerAccounts__primary" disabled={!canSave} title={canSave ? undefined : choice === '' ? 'Choose a change first.' : choice === 'replace_key' ? 'Enter the new key first.' : undefined} onClick={() => void save()}>{busy ? 'Saving…' : 'Save'}</button>
    </div>
    {choice === 'replace_key' && guidance && <div className="providerAccounts__field">
      <label htmlFor={`${id}-key`}>New key for {row.account.label}</label>
      <p className="providerAccounts__keyGuidance">Get a key from {guidance.where}
        {guidance.url !== undefined && <> <a href={guidance.url} target="_blank" rel="noreferrer">Open key page</a></>}</p>
      <p className="providerAccounts__keyGuidance">Looks like <code>{guidance.looksLike}</code></p>
      <input id={`${id}-key`} type="password" autoComplete="off" spellCheck={false} placeholder={guidance.placeholder}
        value={key} disabled={busy} onChange={(event) => setKey(event.target.value)} />
      {source.credential?.source_class === 'environment' && <p className="providerAccounts__keyGuidance">This account then uses the pasted key instead of the one in your environment.</p>}
    </div>}
    {choice === 'remove' && <p className="providerAccounts__keyGuidance">Removing deletes this account, its models and its payer lane from Gormlin
      {source.credential?.source_class === 'pasted_key' ? ', and erases the key Gormlin stored for it' : ''}. Past turns keep their record.</p>}
    {choice === 'disable' && <p className="providerAccounts__keyGuidance">Disabling keeps the account and its models, and stops anything from billing it until you enable it.</p>}
    {lines.length > 0 && <div role="status">{lines.map((line) => <p key={line} className="providerAccounts__meta">
      <StatusIndicator state={stateFor('completed')} showWord={false} />{line}</p>)}</div>}
    {error && <p className="providerAccounts__cause" role="alert"><StatusIndicator state={stateFor('failed')} showWord={false} />{error}</p>}
  </div>;
}
