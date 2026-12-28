import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { createPushedReadController, ReadInvalidated, type PushedReadController } from '../bridge/stateTopic';
import type { RecoveryContext } from '../bridge/reconnectController';
import { usePaneRecoveryReader } from '../shell/paneRecovery';
import type { HostClient } from '../bridge/client';
import type { ConfigView, ExecRuntimeObservation } from '../bridge/configClient';
import { adminErrorText } from './adminErrorText';
import './ExecRuntimesSettings.css';

const LABELS: Readonly<Record<string, string>> = {
  pwsh: 'PowerShell (pwsh)', cmd: 'Command Prompt (cmd)', bash: 'Bash (bash)', wsl: 'Windows Subsystem for Linux (wsl)',
};
// Off Windows the host's one script runtime keeps the id "bash" and runs POSIX sh.
const label = (id: string): string => id === 'bash' && !navigator.platform.startsWith('Win') ? 'POSIX shell (sh)' : LABELS[id] ?? id;

/** The runtimes this host's operating system has, as the host reports them. */
const runtimeIds = (config: ConfigView | null): string[] => config?.exec_runtime_state?.runtimes.map((item) => item.runtime_id) ?? [];

type Drafts = Record<string, string>;
const draftsFrom = (config: ConfigView): Drafts => Object.fromEntries(
  runtimeIds(config).map((id) => [id, config.exec_runtimes[id] ?? '']),
);

export function ExecRuntimesSettings({ client, visible = true }: {
  readonly client: HostClient; readonly visible?: boolean;
}) {
  const [config, setConfig] = useState<ConfigView | null>(null);
  const [drafts, setDrafts] = useState<Drafts>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);

  const owner = useRef<PushedReadController | null>(null);
  const base = useRef<ConfigView | null>(null);
  const editVersion = useRef(0);
  const reset = useRef<{ version: number } | null>(null);
  const shown = useRef(visible);
  shown.current = visible;

  useLayoutEffect(() => {
    const controller = createPushedReadController(client, 'config', async guard => {
      const requestedReset = reset.current;
      try {
        const next = await client.readConfig();
        guard.check();
        setConfig(previous => guard.isCurrent() ? next : previous);
        // Preserve the original edit base on observation-only refreshes.
        if (!base.current || (requestedReset && requestedReset.version === editVersion.current)) {
          base.current = next;
          const version = editVersion.current;
          setDrafts(previous => guard.isCurrent() && version === editVersion.current ? draftsFrom(next) : previous);
        }
        if (reset.current === requestedReset) reset.current = null;
        if (requestedReset) setError(previous => guard.isCurrent() ? null : previous);
        if (guard.recovery) console.info('host.pane.reader_recovered', { pane: 'admin',
          reader: 'admin.exec-runtimes', epoch: guard.epoch });
      } catch (cause) {
        console.warn('host.pane.reader_failed', { pane: 'admin', reader: 'admin.exec-runtimes',
          epoch: guard.epoch, cause: guard.isCurrent() ? 'config-read-refused' : 'superseded' });
        if (guard.isCurrent()) setError(previous => guard.isCurrent()
          ? adminErrorText(cause, 'Runtime configuration readback failed.') : previous);
        throw cause;
      } finally { if (guard.isCurrent() && reset.current === requestedReset) reset.current = null; } // a read that was superseded leaves it to the next one
    }, { isCurrent: () => shown.current, initialRead: false });
    owner.current = controller;
    if (shown.current) void controller.refresh().catch(() => undefined);
    return () => { controller.dispose(); if (owner.current === controller) owner.current = null; };
  }, [client]);
  useLayoutEffect(() => {
    if (!visible) { reset.current = null; owner.current?.invalidate(); }
    else void owner.current?.refresh().catch(() => undefined);
  }, [visible]);

  const refresh = useCallback(async (_epoch: number, context: RecoveryContext) => {
    if (!owner.current) throw new ReadInvalidated();
    await owner.current.refresh(context);
  }, []);
  const invalidate = useCallback(() => { reset.current = null; owner.current?.invalidate(); }, []);
  usePaneRecoveryReader({ id: 'admin.exec-runtimes', refresh, invalidate, visible });

  const readback = async () => {
    const controller = owner.current;
    if (!controller) return;
    reset.current = { version: editVersion.current };
    setBusy(true);
    try { await controller.refresh(); }
    catch { /* The read owner presents the original read failure. */ }
    finally { if (owner.current === controller) setBusy(previous => owner.current === controller ? false : previous); }
  };

  const save = async () => {
    const capturedBase = base.current;
    const controller = owner.current;
    if (!config || !capturedBase || !controller || busy) return;
    const version = editVersion.current;
    const current = () => owner.current === controller && shown.current;
    setBusy(true); setError(null); setStatus(null);
    // A saved value for a runtime this system does not have is kept as it is.
    const runtimeSet = new Set<string>(runtimeIds(capturedBase));
    const overrides: Record<string, string> = Object.fromEntries(
      Object.entries(capturedBase.exec_runtimes).filter(([id]) => !runtimeSet.has(id)),
    );
    for (const id of runtimeSet) {
      const value = drafts[id]?.trim() ?? '';
      if (value) overrides[id] = value;
    }
    try {
      const receipt = await client.applyConfig({ patch: { exec_runtimes: overrides } });
      if (!current()) return;
      if (receipt.outcome !== 'applied') {
        setError(previous => current() ? (receipt.message || receipt.outcome) : previous);
        return;
      }
      reset.current = { version };
      await controller.refresh();
      if (owner.current === controller && shown.current) {
        setStatus(previous => current() ? 'Saved.' : previous);
      }
    } catch (cause) {
      if (owner.current === controller && shown.current)
        setError(previous => current() ? adminErrorText(cause, 'Runtime overrides could not be saved and read back.') : previous);
    } finally { if (owner.current === controller) setBusy(previous => owner.current === controller ? false : previous); }
  };

  const observations = new Map<string, ExecRuntimeObservation>(
    config?.exec_runtime_state?.runtimes.map((item) => [item.runtime_id, item]) ?? [],
  );
  return <div className="adminRuntime__card execRuntimes" aria-labelledby="exec-runtimes-heading">
    <h2 id="exec-runtimes-heading">Command runtimes</h2>
    <p className="adminRuntime__help" title="Set an executable override for each named runtime. Leave a field blank to use host discovery for that runtime. Changes apply to newly accepted work.">Blank uses host discovery. Applies to new work.</p>
    {config && runtimeIds(config).length === 0 && <p className="adminRuntime__notice">The host did not report its command runtimes.</p>}
    {runtimeIds(config).map((id) => {
      const observed = observations.get(id);
      return <fieldset className="execRuntimes__runtime" key={id}>
        <legend>{label(id)}</legend>
        <label className="adminRuntime__field" htmlFor={`exec-runtime-${id}`}>Executable override
          <input id={`exec-runtime-${id}`} value={drafts[id] ?? ''} onChange={(event) => { editVersion.current++; setDrafts({ ...drafts, [id]: event.target.value }); }} disabled={busy} placeholder="Host discovery" />
        </label>
        <dl><dt>Saved desired value</dt><dd><code>{config?.exec_runtimes[id] || 'Host discovery'}</code></dd>
          {observed?.state && <><dt>State</dt><dd>{observed.state}</dd></>}
          {observed?.executable && <><dt>Executable</dt><dd><code>{observed.executable}</code></dd></>}
          {observed?.source && <><dt>Found by</dt><dd>{observed.source}</dd></>}
          {observed?.cause && <><dt>Unresolved cause</dt><dd className="adminRuntime__cause">{observed.cause}</dd></>}
        </dl>
      </fieldset>;
    })}
    <div className="execRuntimes__actions">
      <button type="button" onClick={() => void readback()} disabled={busy}>{busy ? 'Working\u2026' : 'Refresh runtime state'}</button>
      <button type="button" onClick={() => void save()} disabled={busy || runtimeIds(config).length === 0}>Save runtime settings</button>
    </div>
    {error && <p role="alert" className="adminRuntime__cause"><CodedMessage text={error} /></p>}
    {status && <p role="status" className="adminRuntime__status">{status}</p>}
  </div>;
}
