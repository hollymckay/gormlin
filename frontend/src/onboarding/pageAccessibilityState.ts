import type { ConfigApplyReceipt, PageAccessibilityPolicy, RequestPolicyClient } from '../bridge/configClient';
import type { UIEventInput } from '../bridge/uiEventClient';
import { hostRefused, transportDropCause } from '../bridge/transportDropCause';
import { setupCause } from './setupDiagnostics';

type Choice = Exclude<PageAccessibilityPolicy, ''>;
interface Pending { readonly choice: Choice; readonly command: string; attempt?: 'sent' | 'rejected' }
export interface PageAccessibilityState { readonly loaded: boolean; readonly version: number; readonly preference?: PageAccessibilityPolicy; readonly revision?: number; readonly persisting: boolean; readonly error: string }
/**
 * Shares the actual config authority. It makes one attempt per action: a failure is shown with the host's cause and an
 * explicit Retry (read()). Only one that died with the connection is retried by itself, on the next one.
 *
 * The host applies the individual preference to live settings. An unconfirmed save keeps its command for Retry.
 */
export class PageAccessibilityOwner {
  private readonly client: Pick<RequestPolicyClient, 'readConfig' | 'applyConfig'>;
  private readonly report: (event: UIEventInput) => void;
  private readonly mint: () => string;
  private version = 0;
  private current?: { revision: number; preference: PageAccessibilityPolicy };
  private pending?: Pending;
  private queued?: Choice;
  private alive = false;
  private ready = false;
  private epoch = 0;
  private working = false;
  private rerun = false;
  private refresh = false;
  private error = '';
  private dropped = false;
  private listener?: (state: PageAccessibilityState) => void;
  constructor(client: Pick<RequestPolicyClient, 'readConfig' | 'applyConfig'>, report: (event: UIEventInput) => void, mint: () => string = () => crypto.randomUUID()) {
    this.client = client; this.report = report; this.mint = mint;
  }
  snapshot(): PageAccessibilityState { return { loaded: Boolean(this.current), version: this.version, preference: this.current?.preference, revision: this.current?.revision, persisting: Boolean(this.pending), error: this.error }; }
  start(listener: (state: PageAccessibilityState) => void): void { this.alive = true; this.epoch += 1; this.working = false; this.rerun = false; this.listener = listener; this.publish(); void this.run(); }
  stop(): void { this.alive = false; this.epoch += 1; this.listener = undefined; }
  setReady(ready: boolean): void { this.ready = ready; if (ready) void this.run(); }
  /** Retry the outstanding choice or refresh the saved preference. An unconfirmed save reuses the exact command. */
  read(): void {
    if (!this.pending) this.refresh = true;
    if (this.working) { this.rerun ||= this.refresh; return; }
    if (this.pending?.attempt === 'rejected') {
      this.pending = { choice: this.queued ?? this.pending.choice, command: this.mint() };
      this.queued = undefined;
    } else if (this.pending) {
      this.pending.attempt = undefined;
    }
    void this.run();
  }
  /** A new connection: what failed only because the old one was gone is asked again. */
  connected(): void { if (this.dropped) { this.dropped = false; this.read(); } }
  /** Observe a config push without replaying an outstanding choice. */
  follow(): void {
    if (this.pending) { this.report({ level: 'info', event: 'onboarding.accessibility_push_read_skipped', surface: 'onboarding', operation_id: this.pending.command, fields: { cause: 'choice_pending' } }); return; }
    this.refresh = true; if (this.working) this.rerun = true; else void this.run();
  }
  choose(choice: Choice): void {
    if (this.pending) this.queued = choice;
    else {
      this.pending = { choice, command: this.mint() };
      this.rerun ||= this.working;
    }
    this.publish(); void this.run();
  }
  private publish(): void { if (this.alive) this.listener?.(this.snapshot()); }
  private failed(stage: string, value: unknown): void {
    this.dropped = transportDropCause(value) !== null;
    const cause = setupCause(value); this.error = `Accessibility preference could not be ${stage === 'read' ? 'read' : 'saved'} (${cause}).`;
    this.report({ level: 'warn', event: `onboarding.accessibility_${stage}_failed`, cause, surface: 'onboarding', operation_id: this.pending?.command,
      fields: { observed_revision: this.current?.revision ?? null } });
    this.publish();
  }
  private valid(epoch: number): boolean { return this.alive && epoch === this.epoch; }
  private async run(): Promise<void> {
    if (!this.alive || !this.ready || this.working) return;
    this.working = true; const epoch = this.epoch; let stage = 'read';
    try {
      if ((!this.pending || this.pending.attempt) && (!this.current || this.refresh)) {
        this.refresh = false;
        const view = await this.client.readConfig(); if (!this.valid(epoch)) return;
        this.current = { revision: view.revision, preference: view.general.page_accessibility_policy }; this.version += 1;
        if (!this.pending) this.error = '';
        this.publish();
      }
      const pending = this.pending;
      if (!pending || pending.attempt || !this.valid(epoch)) return;
      pending.attempt = 'sent';
      stage = 'persist';
      const receipt = await this.client.applyConfig({ command_id: pending.command, patch: { general: { page_accessibility_policy: pending.choice } } });
      if (this.valid(epoch)) this.received(pending, receipt);
    } catch (cause) {
      if (!this.valid(epoch)) return;
      // The host runs a command once, so what it refused needs a new one; what it did not answer keeps its command.
      if (stage === 'persist' && this.pending && hostRefused(cause)) this.pending.attempt = 'rejected';
      this.failed(stage, cause);
    } finally {
      if (epoch !== this.epoch) return;
      this.working = false;
      if (this.rerun) { this.rerun = false; void this.run(); }
    }
  }
  private received(pending: Pending, receipt: ConfigApplyReceipt): void {
    if (receipt.outcome === 'applied' && receipt.resulting_revision !== null) {
      this.current = { revision: receipt.resulting_revision, preference: pending.choice };
      this.report({ level: 'info', event: 'onboarding.accessibility_saved', surface: 'onboarding', operation_id: pending.command, fields: { revision: receipt.resulting_revision, preference: pending.choice } });
      this.pending = undefined; this.error = '';
      if (this.queued && this.queued !== pending.choice) this.pending = { choice: this.queued, command: this.mint() };
      this.queued = undefined; this.rerun ||= this.pending !== undefined || this.refresh; this.publish(); return;
    }
    if (receipt.outcome === 'rejected') pending.attempt = 'rejected';
    this.failed('persist', { code: receipt.error_code ?? receipt.outcome });
  }
}
