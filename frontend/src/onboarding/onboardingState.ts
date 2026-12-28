import type { ConfigApplyReceipt, ConfigView, OnboardingPreference, RequestPolicyClient } from '../bridge/configClient';
import type { UIEventInput } from '../bridge/uiEventClient';
import { hostRefused, transportDropCause } from '../bridge/transportDropCause';
import { causeWords } from './onboardingCauseWords';

/** How the person ended setup. */
export type OnboardingChoice = Exclude<OnboardingPreference, '' | 'in_progress'>;
export interface OnboardingState {
  readonly phase: 'checking' | 'setup' | 'workspace';
  readonly error: string;
  readonly revision?: number;
  readonly preference?: OnboardingPreference;
  readonly persisting: boolean;
  /** First run is open and not yet saved as in progress: an account added now would hide it after a restart. */
  readonly unmarked: boolean;
}
interface PendingChoice {
  readonly choice: Exclude<OnboardingPreference, ''>;
  readonly command: string;
  attempt?: 'sent' | 'rejected';
}
interface Dependencies {
  client: Pick<RequestPolicyClient, 'readConfig' | 'applyConfig'>;
  report: (event: UIEventInput) => void;
  mint?: () => string;
}
const terminal = (value: OnboardingPreference): boolean => value === 'completed' || value === 'skipped';
/** First run is done when its marker says so, or when the provider graph already holds an account: a profile that
 * predates the plain-file homes lost its marker with the ledger (deleted, nothing imported; the project lead, 2026-10-27), and its
 * accounts are the evidence that setup happened. Only a profile with no account and no marker gets first run, and one whose
 * first run is still marked in progress goes on with it, whatever it connected.
 * This decides whether first run opens. Once open it adds an account itself, so only its own end closes it (firstRun). */
const setupDone = (current: { readonly preference: OnboardingPreference; readonly accounts: number }): boolean =>
  terminal(current.preference) || current.preference !== 'in_progress' && current.accounts > 0;
function classifiedCause(value: unknown): string {
  const row = typeof value === 'object' && value !== null ? value as Record<string, unknown> : {};
  const nested = typeof row.underlying_cause === 'object' && row.underlying_cause !== null ? row.underlying_cause as Record<string, unknown> : {};
  const cause = row.cause_type ?? nested.type ?? row.code;
  return typeof cause === 'string' && /^[a-zA-Z0-9_-]{1,96}$/.test(cause) ? cause : value instanceof Error ? 'config_reply_invalid' : 'config_transport_unavailable';
}

/**
 * One mounted workspace keeps the identity of a possibly committed write. It makes one attempt per action: a failure is
 * shown with the host's cause and an explicit Retry (retry()). Only one that died with the connection is retried by itself, on the next one. Completion is a
 * preference, never admission.
 *
 * The host applies the individual preference to live settings. An unconfirmed save keeps its command for Retry.
 */
export class OnboardingStateOwner {
  private readonly dependencies: Dependencies;
  private current?: { revision: number; preference: OnboardingPreference; accounts: number };
  private accountReported = false;
  private pending?: PendingChoice;
  private queued?: OnboardingChoice;
  private workspace = false;
  private opened = false;
  /** First run is on screen: it stays until the person finishes or skips it, here or in another window. */
  private firstRun = false;
  private refresh = false;
  private alive = false;
  private ready = false;
  private epoch = 0;
  private working = false;
  private rerun = false;
  private listener?: (state: OnboardingState) => void;
  private error = '';
  private dropped = false;
  private readonly mint: () => string;
  constructor(dependencies: Dependencies) { this.dependencies = dependencies; this.mint = dependencies.mint ?? (() => crypto.randomUUID()); }
  snapshot(): OnboardingState {
    return { phase: this.opened || this.firstRun ? 'setup' : this.workspace ? 'workspace' : this.current ? setupDone(this.current) ? 'workspace' : 'setup' : 'checking',
      error: this.error, revision: this.current?.revision, preference: this.current?.preference, persisting: this.pending !== undefined,
      unmarked: this.firstRun && this.current?.preference === '' };
  }
  start(listener: (state: OnboardingState) => void): void { this.alive = true; this.epoch += 1; this.working = false; this.rerun = false; this.listener = listener; this.publish(); void this.run(); }
  stop(): void { this.alive = false; this.epoch += 1; this.listener = undefined; }
  setReady(ready: boolean): void { this.ready = ready; if (ready) void this.run(); }
  /** A new connection: what failed only because the old one was gone is asked again. */
  connected(): void { if (this.dropped) { this.dropped = false; this.retry(); } }
  /** Observe host changes without retrying or replacing an outstanding choice. */
  configChanged(): void {
    if (this.pending) return;
    this.refresh = true;
    if (this.working) this.rerun = true;
    else void this.run();
  }
  /** Retry the outstanding choice or refresh the saved preference. An unconfirmed save reuses the exact command. */
  retry(): void {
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
  open(): void { this.opened = true; this.refresh = true; this.publish(); void this.run(); }
  finish(choice: OnboardingChoice): void {
    this.workspace = true; this.opened = false; this.firstRun = false;
    // A new explicit choice queues behind an unknown prior command. Never lose
    // the identity needed to reconcile a possibly committed write.
    if (this.pending) {
      this.queued = choice;
      // A failed in-progress mark was not the person's action, so their answer does not wait for a Retry of it.
      if (this.pending.choice === 'in_progress' && this.pending.attempt && !this.working) this.retry();
    } else {
      this.pending = { choice, command: this.mint() };
      this.rerun ||= this.working;
    }
    this.publish(); void this.run();
  }
  private publish(): void { if (this.alive) this.listener?.(this.snapshot()); }
  private report(event: string, cause?: string, extra: Record<string, string | number | boolean | null> = {}): void {
    this.dependencies.report({ level: cause ? 'warn' : 'info', event, surface: 'onboarding', ...(cause ? { cause } : {}),
      operation_id: this.pending?.command, fields: { observed_revision: this.current?.revision ?? null, ...extra } });
  }
  private failed(stage: 'read' | 'persist', value: unknown): void {
    const cause = classifiedCause(value);
    this.dropped = transportDropCause(value) !== null;
    this.error = `Setup preference could not be ${stage === 'read' ? 'read' : 'saved'}: ${causeWords(cause)}.${this.workspace ? ' Chat is open for this session.' : ''}`;
    this.report(`onboarding.${stage}_failed`, cause);
    this.publish();
  }
  private valid(epoch: number): boolean { return this.alive && epoch === this.epoch; }
  private async observe(epoch: number): Promise<boolean> {
    this.refresh = false;
    const view: ConfigView = await this.dependencies.client.readConfig();
    if (!this.valid(epoch)) return false;
    this.current = { revision: view.revision, preference: view.general.onboarding, accounts: view.accounts.length };
    const wasFirstRun = this.firstRun;
    this.firstRun = !terminal(this.current.preference) && !this.workspace && (this.firstRun || !setupDone(this.current));
    if (this.firstRun !== wasFirstRun) this.report(this.firstRun ? 'onboarding.first_run_opened' : 'onboarding.first_run_ended_elsewhere', undefined,
      { accounts: this.current.accounts, marker: this.current.preference || 'absent' });
    if (!this.firstRun && this.current.preference === '' && this.current.accounts > 0 && !this.accountReported) {
      // Why first run did not show: once per session, with the evidence that stood in for the missing marker.
      this.accountReported = true;
      this.report('onboarding.marker_absent_accounts_present', undefined, { accounts: this.current.accounts, marker: this.current.preference || 'absent' });
    }
    // A successful read is the only automatic path into setup.
    if (!this.pending) this.error = '';
    // run() saves the mark next, before the open setup lets an account be added.
    if (this.firstRun && this.current.preference === '' && !this.pending) this.pending = { choice: 'in_progress', command: this.mint() };
    this.publish(); return true;
  }
  private async run(): Promise<void> {
    if (!this.alive || !this.ready || this.working) return;
    this.working = true; const epoch = this.epoch; let stage: 'read' | 'persist' = 'read';
    try {
      if ((!this.pending || this.pending.attempt) && (!this.current || this.refresh)) {
        if (!await this.observe(epoch)) return;
      }
      if (!this.valid(epoch)) return;
      const pending = this.pending;
      if (!pending || pending.attempt) return;
      pending.attempt = 'sent';
      stage = 'persist';
      const receipt = await this.dependencies.client.applyConfig({ command_id: pending.command,
        patch: { general: { onboarding: pending.choice } } });
      if (!this.valid(epoch)) return;
      this.received(pending, receipt);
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
  private received(pending: PendingChoice, receipt: ConfigApplyReceipt): void {
    if (receipt.outcome === 'applied' && receipt.resulting_revision !== null) {
      this.current = { revision: receipt.resulting_revision, preference: pending.choice, accounts: this.current?.accounts ?? 0 };
      this.report('onboarding.persisted', undefined, { marker: pending.choice }); this.pending = undefined; this.error = '';
      if (this.queued && this.queued !== pending.choice) this.pending = { choice: this.queued, command: this.mint() };
      this.queued = undefined; this.rerun ||= this.pending !== undefined || this.refresh; this.publish(); return;
    }
    if (receipt.outcome === 'rejected') pending.attempt = 'rejected';
    this.failed('persist', { code: receipt.error_code ?? receipt.outcome });
  }
}
