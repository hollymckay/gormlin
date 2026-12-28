import type { HostClient } from '../bridge/client';
import { codexInstallActive, type CodexInstallClient } from '../bridge/codexInstallClient';
import { type CodexInstallObservation } from '../bridge/generated/providers.gen';
import type { UIEventInput, UISurface } from '../bridge/uiEventClient';
import { subscribeStateTopic } from '../bridge/stateTopic';
import { setupCause } from './setupDiagnostics';

export interface CodexInstallView { readonly panelOpen: boolean; readonly observation?: CodexInstallObservation; readonly busy: boolean; readonly error: string }
/** Renderer observation lifetime; the host owns the installer beyond this panel. */
export class CodexInstallOwner {
  private readonly client: CodexInstallClient & Pick<HostClient, 'subscribeEvents' | 'subscribeHostReady' | 'uiEvent'>;
  private readonly report: (event: UIEventInput) => void;
  private readonly rediscover: () => void;
  private readonly surface: UISurface;
  private panelOpen = false;
  private observation?: CodexInstallObservation;
  private busy = false;
  private error = '';
  private alive = false;
  private epoch = 0;
  private stopPush?: () => void;
  private stopReady?: () => void;
  private listener?: (state: CodexInstallView) => void;
  private settled?: string;
  constructor(client: CodexInstallClient & Pick<HostClient, 'subscribeEvents' | 'subscribeHostReady' | 'uiEvent'>, report: (event: UIEventInput) => void, rediscover: () => void, surface: UISurface = 'admin') {
    this.client = client; this.report = report; this.rediscover = rediscover; this.surface = surface;
  }
  snapshot(): CodexInstallView { return { panelOpen: this.panelOpen, observation: this.observation, busy: this.busy, error: this.error }; }
  start(listener: (state: CodexInstallView) => void): void {
    this.alive = true; this.epoch += 1; this.listener = listener; this.publish();
    // The host reports each change of the install as one event; the observation is read when one arrives.
    this.stopPush ??= subscribeStateTopic(this.client, 'codex.install', () => { void this.read(); });
    this.stopReady ??= this.client.subscribeHostReady(() => { void this.read(); }); // a new connection: what changed meanwhile, or failed with the old one
    void this.read();
  }
  stop(): void { this.alive = false; this.epoch += 1; this.listener = undefined; this.stopPush?.(); this.stopPush = undefined; this.stopReady?.(); this.stopReady = undefined; }
  open(): void { this.panelOpen = true; this.publish(); void this.read(); }
  close(): void { this.panelOpen = false; this.publish(); }
  private publish(): void { if (this.alive) this.listener?.(this.snapshot()); }
  private failed(error: unknown): void {
    const cause = setupCause(error); this.error = `Codex install state could not be confirmed (${cause}). Check again to read it.`;
    this.report({ level: 'warn', event: 'codex.install_observation_failed', surface: this.surface, cause, operation_id: this.observation?.command_id });
    this.publish();
  }
  private received(row: CodexInstallObservation): void {
    this.observation = row; this.error = '';
    this.report({ level: row.state === 'failed' ? 'warn' : 'info', event: 'codex.install_observed', surface: this.surface,
      operation_id: row.command_id, cause: row.cause_type, fields: { state: row.state, exit_code: row.exit_code ?? null, codex_found: row.codex_found ?? null } });
    if (!codexInstallActive(row.state) && row.command_id && row.command_id !== this.settled) { this.settled = row.command_id; this.rediscover(); }
    this.publish();
  }
  async read(): Promise<void> {
    if (!this.alive || this.busy) return;
    const epoch = this.epoch; this.busy = true; this.publish();
    try { const row = await this.client.readCodexInstall(); if (this.alive && epoch === this.epoch) this.received(row); }
    catch (cause) { if (this.alive && epoch === this.epoch) this.failed(cause); }
    finally { this.busy = false; this.publish(); if (this.alive && epoch !== this.epoch) void this.read(); }
  }
  async install(): Promise<void> {
    if (!this.alive || this.busy || this.observation && codexInstallActive(this.observation.state)) return;
    const epoch = this.epoch; this.busy = true; this.publish();
    try { const row = await this.client.installCodex(); if (this.alive && epoch === this.epoch) this.received(row); }
    catch (cause) { if (this.alive && epoch === this.epoch) this.failed(cause); }
    finally { this.busy = false; this.publish(); if (this.alive && epoch !== this.epoch) void this.read(); }
    // A lost install reply is reconciled by Read; an install is never auto-retried.
  }
  async cancel(): Promise<void> {
    const id = this.observation?.command_id;
    if (!this.alive || this.busy || !id || !codexInstallActive(this.observation!.state)) return;
    const epoch = this.epoch; this.busy = true; this.publish();
    try { const row = await this.client.cancelCodexInstall(id); if (this.alive && epoch === this.epoch) this.received(row); }
    catch (cause) { if (this.alive && epoch === this.epoch) this.failed(cause); }
    finally { this.busy = false; this.publish(); if (this.alive && epoch !== this.epoch) void this.read(); }
  }
}
