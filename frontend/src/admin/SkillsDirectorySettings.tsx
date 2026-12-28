import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { ConfigView } from '../bridge/configClient';
import { adminErrorText } from './adminErrorText';
import { createPushedReadController, ReadInvalidated, type PushedReadController, type ReadGuard } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import './SkillsDirectorySettings.css';

const values = (text: string) => text.split(/\r?\n/).filter(value => value.trim() !== '');
type Editor = { text: string; base: ConfigView | null };
const isDirty = (editor: Editor) => editor.base !== null
  && JSON.stringify(values(editor.text)) !== JSON.stringify(editor.base.skills_directories);

export function SkillsDirectorySettings({ client, visible = true }: {
  readonly client: HostClient; readonly visible?: boolean;
}) {
  const [config, setConfig] = useState<ConfigView | null>(null);
  const [editor, setEditor] = useState<Editor>({ text: '', base: null });
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const controller = useRef<PushedReadController | null>(null);
  const saved = useRef<{ next: ConfigView; guard: ReadGuard } | null>(null);
  const shown = useRef(visible);
  shown.current = visible;

  useLayoutEffect(() => {
    const owner = createPushedReadController(client, 'config', async guard => {
      try {
        const next = await client.readConfig();
        guard.check();
        saved.current = { next, guard };
        setConfig(previous => guard.isCurrent() ? next : previous);
        setEditor(previous => !guard.isCurrent() || isDirty(previous) ? previous
          : { text: next.skills_directories.join('\n'), base: next });
      } catch (cause) {
        if (guard.isCurrent()) {
          console.warn('admin.skills-directories.read_failed', {
            reader: 'admin.skills-directories', epoch: guard.epoch,
            cause: cause instanceof ReadInvalidated ? 'superseded' : 'config-read-failed',
          });
          setError(previous => guard.isCurrent()
            ? adminErrorText(cause, 'Skills directory settings could not be read.') : previous);
        }
        throw cause;
      }
    }, { isCurrent: () => shown.current });
    controller.current = owner;
    const refresh = () => { void owner.refresh().catch(() => undefined); };
    window.addEventListener('gormlin.config.changed', refresh);
    return () => {
      window.removeEventListener('gormlin.config.changed', refresh);
      owner.dispose();
      if (controller.current === owner) controller.current = null;
    };
  }, [client]);

  const refresh = useCallback((_epoch: number, context: RecoveryContext) => {
    if (!controller.current) return Promise.reject(new ReadInvalidated());
    return controller.current.refresh(context);
  }, []);
  const invalidate = useCallback(() => controller.current?.invalidate(), []);
  usePaneRecoveryReader({ id: 'admin.skills-directories', refresh, invalidate, visible });
  useLayoutEffect(() => {
    if (!visible) controller.current?.invalidate();
    else void controller.current?.refresh().catch(() => undefined);
  }, [visible]);

  const directoriesText = editor.text;
  const directories = values(directoriesText);
  const dirty = isDirty(editor);
  const save = async () => {
    if (!editor.base) return;
    setBusy(true); setError(null); setStatus(null);
    try {
      const receipt = await client.applyConfig({ patch: { skills_directories: directories } });
      if (receipt.outcome !== 'applied' || receipt.resulting_revision === null) {
        setError((receipt.message || receipt.outcome));
        return;
      }
      const savedRevision = receipt.resulting_revision;
      setStatus(`Directories saved at configuration revision ${savedRevision}.`);
      setEditor(previous => previous.base ? { ...previous, base: { ...previous.base, skills_directories: directories } } : previous);
      try {
        const owner = controller.current;
        if (!owner) throw new ReadInvalidated();
        await owner.refresh();
        if (controller.current !== owner || !shown.current) throw new ReadInvalidated();
        const observation = saved.current;
        observation?.guard.check();
        if (observation) setEditor(previous => observation.guard.isCurrent()
          ? { text: observation.next.skills_directories.join('\n'), base: observation.next } : previous);
      }
      catch (cause) {
        if (cause instanceof ReadInvalidated) return; // a cut read: the next connection reads again
        setError(`Saved at configuration revision ${savedRevision}, but readback failed: ${adminErrorText(cause, 'the saved directories could not be read.')}`);
      }
    } catch (cause) {
      setError(adminErrorText(cause, 'Skills directory settings could not be saved.'));
    } finally { setBusy(false); }
  };

  const discard = () => {
    if (config) setEditor({ text: config.skills_directories.join('\n'), base: config });
    setError(null); setStatus(null);
  };

  return <section className="skillsDirectorySettings" aria-labelledby="skills-directory-heading">
    <h2 id="skills-directory-heading">Skills directories</h2>
    <p className="skillsDirectorySettings__note" title="New messages read skills from these directories. The skill tool lists available skills and loads their instructions. Later directories override same-name skills from earlier directories.">New messages read skills from these directories.</p>
    <label htmlFor="skills-directory-paths">One directory path per line</label>
    <textarea id="skills-directory-paths" value={directoriesText} onChange={(event) => { setEditor({ ...editor, text: event.target.value }); setStatus(null); }} disabled={busy} rows={5} spellCheck={false} />
    <p className="skillsDirectorySettings__help" title="Leave the list empty to disable skill directories. By default, Gormlin uses the profile’s skills folder.">Empty turns them off. Default: profile skills folder.</p>
    <footer><span>{dirty ? 'Unsaved changes' : `Configuration revision ${config?.revision ?? 'not read yet'}`}</span>
      <button type="button" onClick={discard} disabled={busy || !dirty}>Discard</button>
      <button type="button" onClick={() => void save()} disabled={busy || !dirty}>{busy ? 'Saving…' : 'Save directories'}</button>
    </footer>
    {error && <p role="alert" className="skillsDirectorySettings__error"><CodedMessage text={error} /></p>}
    {status && <p role="status" className="skillsDirectorySettings__status">{status}</p>}
  </section>;
}
