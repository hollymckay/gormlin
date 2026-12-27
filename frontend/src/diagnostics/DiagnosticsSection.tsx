import type { HostDiagnosticEntry, HostDiagnosticsReply } from '../bridge/generated/hostDiagnostics.gen';
import { BuildIdentityPanel } from './BuildIdentityPanel';
import { StorageDiagnosticsPanel } from './StorageDiagnosticsPanel';
import { DebugModulesPanel } from './DebugModulesPanel';
import { CopyDiagnosticButton } from './CopyDiagnosticButton';
import { plainDiagnostic } from './diagnosticPlainText';
import { adminTime } from '../admin/adminTime';
import './diagnostics.css';

function RecentProblemsPanel({ reply, error }: { readonly reply: HostDiagnosticsReply | null; readonly error: string | null }) {
  const recent = reply?.recent;
  const entries = recent?.entries ?? [];
  return <section className="diagnostics__section" aria-labelledby="diagnostics-problems-heading">
    <div className="diagnostics__sectionHead"><h2 id="diagnostics-problems-heading">Recent problems</h2><span>What this host session says needs you.</span></div>
    {error && <p className="diagnostics__error" role="status">Diagnostics could not refresh: {error}. The last successful observations remain visible.</p>}
    {!recent && !error && <p role="status">Reading host diagnostics…</p>}
    {recent && entries.length === 0 && <p>Nothing needs you right now.</p>}
    {entries.map((item, index) => <DiagnosticRow key={`${item.previous_session ? 'previous' : 'current'}-${item.seq ?? item.time}-${index}`} entry={item} />)}
    {recent && <footer className="diagnostics__provenance">{recent.rolled_off > 0 && <span>{recent.rolled_off} older entries rolled off.</span>}<span>Full log path: <code>{recent.log_path || 'not reported'}</code></span><span>Session: <code>{reply?.session_id || 'not reported'}</code></span></footer>}
  </section>;
}
function DiagnosticRow({ entry }: { readonly entry: HostDiagnosticEntry }) {
  const level = entry.level.toLocaleUpperCase();
  const plain = plainDiagnostic(entry);
  const technical: (readonly [string, string])[] = [...plain.technical, ...Object.entries(entry.attrs)];
  return <article className={`diagnostics__row${entry.previous_session ? ' diagnostics__row--previous' : ''}`}>
    <p className="diagnostics__personCan">{entry.person_can}</p>
    <div className="diagnostics__rowTop"><time dateTime={entry.time}>{adminTime(entry.time)}</time>{entry.previous_session && <span className="diagnostics__previous">Previous session</span>}</div>
    <details><summary>Details</summary>
      <div className="diagnostics__rowTop"><span className={`diagnostics__level diagnostics__level--${level.toLowerCase()}`}><span aria-hidden="true">{level === 'ERROR' ? '●' : '▲'}</span> {level}</span><span className="diagnostics__module">{entry.module || 'module not reported'}</span></div>
      <p>{plain.message}</p>
      {plain.detail !== '' && <p className="diagnostics__cause">{plain.detail}</p>}
      {entry.operation_id && <div className="diagnostics__operation">Operation <code>{entry.operation_id}</code> <CopyDiagnosticButton text={entry.operation_id} label="Copy" description={`Copy operation ID ${entry.operation_id}`} /></div>}
      {technical.length > 0 && <dl>{technical.map(([key, value]) => <div key={key}><dt>{key}</dt><dd>{value}</dd></div>)}</dl>}
    </details>
  </article>;
}
export function DiagnosticsSection({ reply, error, unseen, client, active }: { readonly reply: HostDiagnosticsReply | null; readonly error: string | null; readonly unseen: number; readonly client: import('../bridge/client').HostClient; readonly active: boolean }) {
  return <section className="adminView__section diagnostics" aria-labelledby="admin-diagnostics-heading">
    <header className="adminView__pageHeader"><h1 id="admin-diagnostics-heading">Diagnostics</h1><p>Recent host observations and build identity. A missing value is shown as not reported.</p></header>
    <div className="diagnostics__mounts">
      <RecentProblemsPanel reply={reply} error={error} />
      <BuildIdentityPanel reply={reply} error={error} />
      <StorageDiagnosticsPanel reply={reply} />
      <DebugModulesPanel client={client} active={active} />
    </div>
    {unseen > 0 && <span className="diagnostics__srOnly" aria-live="polite">{unseen} unseen problems</span>}
  </section>;
}
