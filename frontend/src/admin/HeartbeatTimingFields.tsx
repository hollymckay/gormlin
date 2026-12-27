import type { HostClient } from '../bridge/client';
import type { HeartbeatTriggerKind, HeartbeatWhileBusy } from '../bridge/generated/heartbeat.gen';
import { CRON_SHAPE, type TimingKind, type TriggerDraft } from './heartbeatTiming';
import { serverNote, useMCPServerChoices } from './useMCPServerChoices';

interface Props {
  readonly kind: TimingKind; readonly interval: string; readonly cron: string; readonly trigger: TriggerDraft; readonly disabled: boolean;
  readonly client: HostClient;
  readonly onKind: (k: TimingKind) => void; readonly onInterval: (v: string) => void; readonly onCron: (v: string) => void;
  readonly onTrigger: (t: TriggerDraft) => void;
}

export function HeartbeatTimingFields({ kind, interval, cron, trigger, disabled, client, onKind, onInterval, onCron, onTrigger }: Props) {
  return <>
    <label>Timing<select value={kind} disabled={disabled} onChange={(e) => onKind(e.target.value as TimingKind)}>
      <option value="interval">Repeat every N minutes (heartbeat)</option>
      <option value="cron">Cron expression (local time)</option>
      <option value="trigger">When a trigger fires (MCP resource or browser tab)</option>
    </select></label>
    {kind === 'interval'
      ? <label>Interval in minutes<input type="number" min="0.5" max="525600" step="any" value={interval} disabled={disabled} onChange={(e) => onInterval(e.target.value)} /></label>
      : kind === 'cron'
        ? <label>Cron expression<input type="text" value={cron} disabled={disabled} onChange={(e) => onCron(e.target.value)} placeholder="30 9 * * 1-5" />
          <small className="heartbeat__help">{CRON_SHAPE}.</small></label>
        : <TriggerFields client={client} trigger={trigger} disabled={disabled} onTrigger={onTrigger} />}
  </>;
}

function TriggerFields({ client, trigger, disabled, onTrigger }: Pick<Props, 'client' | 'trigger' | 'disabled' | 'onTrigger'>) {
  const { servers, error } = useMCPServerChoices(client, true);
  const set = (change: Partial<TriggerDraft>) => onTrigger({ ...trigger, ...change });
  const known = servers?.some((s) => s.name === trigger.server) ?? false;
  return <>
    <label>Trigger<select value={trigger.kind} disabled={disabled} onChange={(e) => set({ kind: e.target.value as HeartbeatTriggerKind })}>
      <option value="mcp_resource">An MCP server reports a resource change</option>
      <option value="browser_tab">A browser tab's element changes</option>
    </select></label>
    {trigger.kind === 'browser_tab'
      ? <>
        <label>Page URL<input type="text" value={trigger.uri} disabled={disabled} onChange={(e) => set({ uri: e.target.value })} placeholder="The tab's page URL, exactly" /></label>
        <label>Element selector<input type="text" value={trigger.selector} disabled={disabled} onChange={(e) => set({ selector: e.target.value })} placeholder="CSS selector of the element whose text is watched" /></label>
      </>
      : <>
        <label>MCP server<select value={trigger.server} disabled={disabled} onChange={(e) => set({ server: e.target.value })}>
          <option value="">{servers === null && !error ? 'Reading MCP servers.' : 'Choose a server'}</option>
          {(servers ?? []).map((s) => <option key={s.name} value={s.name}>{s.name}{serverNote(s)}</option>)}
          {trigger.server && servers !== null && !known && <option value={trigger.server}>{trigger.server} (not configured)</option>}
          {trigger.server && servers === null && <option value={trigger.server}>{trigger.server}</option>}
        </select>
          {error && <small className="heartbeat__help">The MCP server list could not be read: {error}</small>}
          {servers !== null && servers.length === 0 && <small className="heartbeat__help">No MCP servers are configured. Add one under External MCP servers.</small>}
        </label>
        <label>Resource<input type="text" value={trigger.uri} disabled={disabled} onChange={(e) => set({ uri: e.target.value })} placeholder="The resource address, exactly as the server lists it" /></label>
      </>}
    <label>At most once every N seconds<input type="number" min="0" max="86400" step="1" value={trigger.minGap} disabled={disabled} onChange={(e) => set({ minGap: e.target.value })} /></label>
    <label>If the agent is busy<select value={trigger.whileBusy} disabled={disabled} onChange={(e) => set({ whileBusy: e.target.value as HeartbeatWhileBusy })}>
      <option value="drop">Skip it</option>
      <option value="hold">Give it to the agent at its next tool call</option>
    </select></label>
  </>;
}