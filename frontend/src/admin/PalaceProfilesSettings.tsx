import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { PalaceProfile, PalaceProfileStatus } from '../bridge/configClient';
import { adminErrorText } from './adminErrorText';
import { useAnnouncer } from '../shell/useAnnouncer';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import type { RefreshVisibleView } from '../shell/useHostConnection';
import './PalaceProfilesSettings.css';

const roleNames = ['personal', 'shared', 'about', 'project', 'sessions', 'handoff'] as const;
type RoleName = typeof roleNames[number];
interface ProfileDraft extends Omit<PalaceProfile, 'databases' | 'roles'> {
  readonly draftKey: string; readonly databasesText: string; readonly rolesDefined: boolean; readonly roleDraft: Record<RoleName, string>;
}
interface SavedProfilesSnapshot {
  readonly rows: ProfileDraft[]; readonly profileStatus: PalaceProfileStatus;
}
const roleToken = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
const draftsFrom = (profiles: readonly PalaceProfile[]): ProfileDraft[] => profiles.map((profile) => ({
  name: profile.name, standing: profile.standing, draftKey: crypto.randomUUID(), databasesText: profile.databases?.join('\n') ?? '',
  rolesDefined: profile.roles !== undefined,
  roleDraft: Object.fromEntries(roleNames.map((role) => [role, profile.roles?.[role] ?? ''])) as Record<RoleName, string>,
}));
const cloneDrafts = (profiles: readonly ProfileDraft[]) => profiles.map((profile) => ({ ...profile, roleDraft: { ...profile.roleDraft } }));
function profilesForSave(drafts: readonly ProfileDraft[]): PalaceProfile[] {
  if (drafts.length > 64) throw new Error('Palace profiles can contain at most 64 entries.');
  const names = new Set<string>();
  return drafts.map((profile, index) => {
    if (!profile.name.trim() || profile.name.trim() !== profile.name || /[\p{Cc}]/u.test(profile.name) || new TextEncoder().encode(profile.name).length > 128) {
      throw new Error(`Profile ${index + 1}: use a nonblank, unpadded name of at most 128 UTF-8 bytes without control characters.`);
    }
    if (names.has(profile.name)) throw new Error(`Profile ${index + 1}: this profile name is already listed.`);
    names.add(profile.name);
    const databases = profile.databasesText === '' ? [] : profile.databasesText.split(/\r?\n/);
    if (databases[databases.length - 1] === '' && /\r?\n$/.test(profile.databasesText)) databases.pop();
    if (databases.length > 16) throw new Error(`Profile ${profile.name || index + 1}: at most 16 databases are allowed.`);
    const seen = new Set<string>();
    for (const name of databases) {
      if (name.trim() === '' || name.trim() !== name) throw new Error(`Profile ${profile.name || index + 1}: database names must be nonblank and have no leading or trailing spaces.`);
      if (/[\/\\:\p{Cc}]/u.test(name)) throw new Error(`Profile ${index + 1}: database names cannot contain slashes, colons or control characters.`);
      if (seen.has(name)) throw new Error(`Profile ${profile.name || index + 1}: database ${JSON.stringify(name)} is listed twice.`);
      seen.add(name);
    }
    if (!profile.rolesDefined) return { name: profile.name, databases, standing: profile.standing };
    for (const role of roleNames) {
      const database = profile.roleDraft[role];
      if (database !== '' && !roleToken.test(database)) throw new Error(`Profile ${profile.name || index + 1}: ${role} must be a whole database token of letters, digits, underscore or hyphen (maximum 64 characters).`);
    }
    return { name: profile.name, databases, standing: profile.standing, roles: { ...profile.roleDraft } };
  });
}
const blankProfile = (): ProfileDraft => ({ name: '', standing: false, draftKey: crypto.randomUUID(), databasesText: '', rolesDefined: true,
  roleDraft: { personal: '', shared: '', about: '', project: '', sessions: '', handoff: '' } });

function ProfileEditor({ profile, onChange, onRemove, disabled }: { readonly profile: ProfileDraft; readonly onChange: (next: ProfileDraft) => void; readonly onRemove: () => void; readonly disabled: boolean }) {
  const set = (patch: Partial<ProfileDraft>) => onChange({ ...profile, ...patch });
  return <article className="palaceProfiles__profile">
    <header><h3>{profile.name || 'New profile'}</h3><button type="button" disabled={disabled} onClick={onRemove}>Remove profile</button></header>
    <div className="palaceProfiles__fields">
      <label>Profile name<input disabled={disabled} value={profile.name} onChange={(event) => set({ name: event.target.value })} /></label>
      <label className="palaceProfiles__check"><input disabled={disabled} type="checkbox" checked={profile.standing} onChange={(event) => set({ standing: event.target.checked })} />Standing profile</label>
      <label className="palaceProfiles__wide">Databases covered by this profile, one exact name per line<textarea disabled={disabled} rows={3} value={profile.databasesText} onChange={(event) => set({ databasesText: event.target.value })} spellCheck={false} /></label>
    </div>
    <label className="palaceProfiles__check"><input disabled={disabled} type="checkbox" checked={profile.rolesDefined} onChange={(event) => set({ rolesDefined: event.target.checked })} />Configure six-role bootstrap routing</label>
    {profile.rolesDefined ? <div className="palaceProfiles__roles">{roleNames.map((role) => <label key={role}>{role}<input disabled={disabled} value={profile.roleDraft[role]} onChange={(event) => set({ roleDraft: { ...profile.roleDraft, [role]: event.target.value } })} placeholder="Whole database name, or blank" /></label>)}</div>
      : <p className="palaceProfiles__help" title="Roles are omitted. Bootstrap keeps its explicit unresolved role-routing refusal for this profile.">Roles are off. Bootstrap refuses to route this profile.</p>}
    <p className="palaceProfiles__help" title="Role names are stored literally. Blank roles stay unassigned; no database names are derived from the profile name or from another role. At least one role must be set for bootstrap to route this profile.">Blank roles stay unassigned. Set at least one to route.</p>
  </article>;
}

interface Editor {
  resetVersion: number; latestSaved: SavedProfilesSnapshot | null; draftBase: SavedProfilesSnapshot | null; draft: ProfileDraft[];
}
const isDirty = (value: Editor) => value.latestSaved !== value.draftBase
  || JSON.stringify(value.draftBase?.rows ?? []) !== JSON.stringify(value.draft);

export function PalaceProfilesSettings({ client, visible = true }: { readonly client: HostClient; readonly visible?: boolean }) {
  const [editor, setEditor] = useState<Editor>({ resetVersion: 0, latestSaved: null, draftBase: null, draft: [] });
  const { latestSaved, draftBase, draft } = editor;
  const [busy, setBusy] = useState(false); const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null); const [readError, setReadError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const { announce } = useAnnouncer();
  const [loadedAnnouncement, setLoadedAnnouncement] = useState<{ snapshot: SavedProfilesSnapshot; current(): boolean } | null>(null);
  const observed = useRef<{ snapshot: SavedProfilesSnapshot; current(): boolean } | null>(null);
  const controller = useRef<PushedReadController | null>(null);
  const displayed = useRef(visible);
  const resetRequest = useRef(0); const cancelledReset = useRef(0);
  const generation = useRef(0);
  const dirty = isDirty(editor);
  const profileStatus = latestSaved?.profileStatus;
  const setDraft = (update: (rows: ProfileDraft[]) => ProfileDraft[]) =>
    setEditor(previous => ({ ...previous, draft: update(previous.draft) }));
  const loadSaved = (snapshot: SavedProfilesSnapshot) => {
    setEditor(previous => ({ ...previous, draftBase: snapshot, draft: cloneDrafts(snapshot.rows) }));
    const owner = controller.current, admitted = generation.current;
    setLoadedAnnouncement({ snapshot, current: () => displayed.current
      && controller.current === owner && generation.current === admitted });
  };
  useLayoutEffect(() => {
    if (!loadedAnnouncement) return;
    if (visible && loadedAnnouncement.current() && draftBase === loadedAnnouncement.snapshot) {
      announce('polite', 'Loaded saved Palace profiles.');
    }
    setLoadedAnnouncement(null);
  }, [loadedAnnouncement, draftBase, announce, visible]);
  const reload = async () => {
    const owner = controller.current;
    const admitted = generation.current;
    if (!owner) return;
    try {
      await owner.refresh();
      const result = observed.current;
      if (controller.current === owner && admitted === generation.current && result?.current()) {
        setLoadedAnnouncement(result);
      }
    } catch { /* The shared reader retains the original failure and renders it. */ }
  };
  useLayoutEffect(() => {
    displayed.current = visible;
    if (!visible) { generation.current++; controller.current?.invalidate(); }
  }, [visible]);
  useLayoutEffect(() => {
    const owner = createPushedReadController(client, 'config', async guard => {
      const reset = resetRequest.current;
      setRefreshing(previous => guard.isCurrent() ? true : previous);
      try {
        const view = await client.readConfig();
        guard.check();
        const snapshot = { rows: draftsFrom(view.palace_profile_status.desired), profileStatus: view.palace_profile_status };
        observed.current = { snapshot, current: guard.isCurrent };
        const resetAllowed = reset > cancelledReset.current;
        setEditor(previous => {
          if (!guard.isCurrent()) return previous;
          const resetDraft = reset > previous.resetVersion && resetAllowed;
          return !resetDraft && isDirty(previous)
            ? { ...previous, latestSaved: snapshot }
            : { resetVersion: reset, latestSaved: snapshot, draftBase: snapshot, draft: cloneDrafts(snapshot.rows) };
        });
        setReadError(previous => guard.isCurrent() ? null : previous);
      } catch (cause) {
        if (guard.isCurrent()) {
          setReadError(previous => guard.isCurrent() ? adminErrorText(cause, 'configuration readback failed.') : previous);
          void client.uiEvent({ level: 'error', event: 'pane.read.failed', surface: 'admin', fields: {
            reader: 'admin.palace-profiles', selection: 'palace-profiles', epoch: guard.epoch ?? -1,
            required: guard.recovery !== undefined, cause: cause instanceof ReadInvalidated ? 'invalidated' : 'read-refused',
          } }).catch(() => undefined);
        }
        throw cause;
      } finally {
        setRefreshing(previous => guard.isCurrent() ? false : previous);
      }
    }, { isCurrent: () => displayed.current, initialRead: false });
    controller.current = owner;
    return () => { generation.current++; owner.dispose(); if (controller.current === owner) controller.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    if (visible) void controller.current?.refresh().catch(() => undefined);
  }, [client, visible]);
  const refresh = useCallback<RefreshVisibleView>((_epoch, context) =>
    controller.current?.refresh(context) ?? Promise.reject(new ReadInvalidated()), []);
  const invalidate = useCallback(() => { generation.current++; controller.current?.invalidate(); }, []);
  usePaneRecoveryReader({ id: 'admin.palace-profiles', refresh, invalidate, visible });
  const save = async (retrySaved = false) => {
    const snapshot = retrySaved ? latestSaved : draftBase;
    if (retrySaved && !snapshot) return;
    const owner = controller.current;
    const admitted = generation.current;
    const current = () => owner !== null && controller.current === owner && displayed.current && admitted === generation.current;
    setBusy(true); setError(null); setStatus(null);
    try {
      const profiles = profilesForSave(retrySaved && snapshot ? snapshot.rows : draft);
      // Retry validates the saved list, then sends that exact observed value,
      // not the editor's older base or a reconstructed/normalized replacement.
      const desired = retrySaved && snapshot ? snapshot.profileStatus.desired : profiles;
      const receipt = await client.applyConfig({ patch: { palace_profiles: desired } });
      if (!current()) return;
      if (receipt.outcome !== 'applied' || receipt.resulting_revision === null) { setError(previous => current() ? (receipt.message || receipt.outcome) : previous); return; }
      // The earlier read is now known to predate this save. Until readback
      // succeeds it must not supply Discard or a purported saved-value retry.
      owner?.invalidate();
      setEditor(previous => current() ? { ...previous, latestSaved: null } : previous);
      resetRequest.current++;
      const messages = ['Palace profiles saved.'];
      if (receipt.consumer_errors.length) messages.push(`Consumer reported: ${receipt.consumer_errors.join(' · ')}`);
      if (current()) setStatus(previous => current() ? messages.join(' ') : previous);
      try { await owner!.refresh(); cancelledReset.current = resetRequest.current; }
      catch (cause) { if (!(cause instanceof ReadInvalidated)) cancelledReset.current = resetRequest.current; } // a cut read: the next connection reads again
    } catch (cause) {
      if (current()) setError(previous => current() ? adminErrorText(cause, 'Palace profiles could not be saved.') : previous);
    } finally { setBusy(previous => controller.current === owner ? false : previous); }
  };
  const locked = busy || refreshing;
  const retry = profileStatus && (profileStatus.apply_pending || !profileStatus.desired_matches_effective);
  const editorStatus = !latestSaved ? 'Saved settings have not been read yet.'
    : dirty ? 'Unsaved changes' : 'All changes saved';
  return <section className="palaceProfiles" aria-labelledby="palace-profiles-heading">
    <header><h2 id="palace-profiles-heading">Palace bootstrap profiles</h2><p title="Configure literal database names for the six bootstrap roles.">Map each bootstrap role to an exact database name.</p></header>
    <div className="palaceProfiles__list">{draft.map((profile) => <ProfileEditor key={profile.draftKey} profile={profile} disabled={locked} onChange={(next) => setDraft((items) => items.map((item) => item.draftKey === profile.draftKey ? next : item))} onRemove={() => setDraft((items) => items.filter((item) => item.draftKey !== profile.draftKey))} />)}</div>
    <div className="palaceProfiles__actions"><span>{editorStatus}</span><button type="button" disabled={locked} onClick={() => void reload()}>{refreshing ? 'Reloading…' : 'Reload saved settings'}</button><button type="button" disabled={locked} onClick={() => setDraft((items) => [...items, blankProfile()])}>Add profile</button><button type="button" disabled={locked || !dirty || !latestSaved} onClick={() => { if (latestSaved) { loadSaved(latestSaved); setError(null); setStatus('Loaded the saved Palace profiles.'); } }}>Discard</button><button className="palaceProfiles__primary" type="button" disabled={locked || !dirty} onClick={() => void save()}>{busy ? 'Saving…' : 'Save profiles'}</button></div>
    {profileStatus && nativeStatusText(profileStatus) !== '' && <p role="status">{nativeStatusText(profileStatus)}</p>}
    {retry && !dirty && <button type="button" disabled={locked} onClick={() => void save(true)}>Retry saved profiles</button>}
    {(error ?? readError) && <p className="palaceProfiles__error" role="alert"><CodedMessage text={error ?? readError ?? ''} /></p>}{status && <p role="status">{status}</p>}
  </section>;
}

function nativeStatusText(value: PalaceProfileStatus): string {
  if (value.cause === 'saved_profiles_invalid') return 'Saved profiles contain an invalid name. Correct the profile names and save them; no saved profiles have been erased.';
  if (value.apply_pending) return `Saved profiles are not in use yet. Cause: ${value.cause || 'application pending'}.`;
  if (!value.desired_matches_effective) return `Saved profiles are not in use yet. Saving applies the editor's list. Cause: ${value.cause || 'not synchronized'}.`;
  return '';
}
