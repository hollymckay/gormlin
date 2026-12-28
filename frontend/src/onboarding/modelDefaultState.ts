import type { HostClient } from '../bridge/client';
import type { ConversationModelDefault } from '../bridge/conversationModelChoiceClient';
import { sameRouteModelSelection, type RouteModelChoice } from '../bridge/routeModelChoiceClient';
import type { UIEventInput } from '../bridge/uiEventClient';
import { transportDropCause } from '../bridge/transportDropCause';
import { setupCause } from './setupDiagnostics';

interface Pending { choice: RouteModelChoice; command: string; baseline?: number; unanswered?: boolean }
export interface ModelDefaultState { readonly loaded: boolean; readonly current?: ConversationModelDefault; readonly persisting: boolean; readonly error: string }
const CALL_DEADLINE_MS = 20_000;
type Client = Pick<HostClient, 'conversationModelDefaultRead' | 'conversationModelDefaultSet'>;
/**
 * One mounted workspace keeps a selected semantic route through lost replies. It makes one attempt per action: a failure
 * is shown with the host's cause and an explicit Retry (read()). Only one that died with the connection is retried by itself, on the next one.
 */
export class ModelDefaultOwner {
  private readonly client: Client;
  private readonly report: (event: UIEventInput) => void;
  private readonly mint: () => string;
  private current?: ConversationModelDefault;
  private pending?: Pending;
  private queued?: RouteModelChoice;
  private alive = false;
  private ready = false;
  private epoch = 0;
  private working = false;
  private refresh = false;
  private error = '';
  private dropped = false;
  private listener?: (state: ModelDefaultState) => void;
  constructor(client: Client, report: (event: UIEventInput) => void, mint: () => string = () => crypto.randomUUID()) {
    this.client = client; this.report = report; this.mint = mint;
  }
  snapshot(): ModelDefaultState { return { loaded: Boolean(this.current), current: this.current, persisting: Boolean(this.pending), error: this.error }; }
  start(listener: (state: ModelDefaultState) => void): void { this.alive = true; this.epoch += 1; this.working = false; this.listener = listener; this.publish(); void this.run(); }
  stop(): void { this.alive = false; this.epoch += 1; this.working = false; this.listener = undefined; }
  setReady(ready: boolean): void { this.ready = ready; if (ready) void this.run(); }
  /** The operator's Retry: read again, and resend a pending choice with its same command id. */
  read(): void {
    this.refresh = true;
    if (this.pending && this.error) { this.error = ''; this.publish(); }
    void this.run();
  }
  /** A new connection: what failed only because the old one was gone is asked again. */
  connected(): void { if (this.dropped) { this.dropped = false; this.read(); } }
  choose(choice: RouteModelChoice): void {
    const copied = { ...choice };
    if (this.pending) this.queued = copied;
    else this.pending = { choice: copied, command: this.mint(), baseline: this.current?.revision };
    this.error = ''; this.publish(); void this.run();
  }
  private publish(): void { if (this.alive) this.listener?.(this.snapshot()); }
  private failed(stage: string, value: unknown): void {
    this.dropped = transportDropCause(value) !== null;
    const cause = setupCause(value); const verb = stage === 'read' ? 'read' : 'saved';
    this.error = `Starting model could not be ${verb} (${cause}).`;
    this.report({ level: 'warn', event: `onboarding.model_${stage}_failed`, cause, surface: 'onboarding', operation_id: this.pending?.command,
      fields: { revision: this.current?.revision ?? null } });
    this.publish();
  }
  /** A call that never settles must not wedge the owner; it counts as a failed attempt. */
  private bounded<T>(call: Promise<T>): Promise<T> {
    return new Promise<T>((resolve, reject) => {
      const timer = setTimeout(() => reject({ code: 'owner_call_deadline' }), CALL_DEADLINE_MS);
      call.then((value) => { clearTimeout(timer); resolve(value); }, (cause: unknown) => { clearTimeout(timer); reject(cause); });
    });
  }
  private valid(epoch: number): boolean { return this.alive && epoch === this.epoch; }
  private complete(pending: Pending, observed: ConversationModelDefault): void {
    this.current = observed; this.pending = undefined; this.error = '';
    // The save succeeded, so this is a receipt (info) whether or not earlier attempts failed; the failures were warned.
    this.report({ level: 'info', event: 'onboarding.model_saved', surface: 'onboarding', operation_id: pending.command,
      fields: { revision: observed.revision, route: pending.choice.route_instance_id, model: pending.choice.vendor_model_id, mode: pending.choice.execution_mode } });
    if (this.queued && !sameRouteModelSelection(this.queued, pending.choice)) this.pending = { choice: this.queued, command: this.mint(), baseline: observed.revision };
    this.queued = undefined; this.publish();
  }
  private async run(): Promise<void> {
    if (!this.alive || !this.ready || this.working) return;
    this.working = true; const epoch = this.epoch; let stage = this.pending ? 'persist' : 'read';
    try {
      stage = 'read';
      if (!this.current || this.refresh || this.pending?.unanswered) {
        const observed = await this.bounded(this.client.conversationModelDefaultRead()); if (!this.valid(epoch)) return;
        this.current = observed; this.refresh = false; if (!this.pending) this.error = ''; this.publish();
        const pending = this.pending;
        if (pending?.unanswered && observed.route_model && sameRouteModelSelection(observed.route_model, pending.choice)) { this.complete(pending, observed); return; }
        if (pending?.unanswered && pending.baseline !== undefined && observed.revision > pending.baseline) {
          this.pending = undefined; this.queued = undefined; this.error = 'The current starting model changed in another edit. That choice has been preserved.';
          this.report({ level: 'info', event: 'onboarding.model_changed', surface: 'onboarding', operation_id: pending.command, fields: { revision: observed.revision } });
          this.publish(); return;
        }
      }
      const pending = this.pending; if (!pending || !this.valid(epoch)) return;
      pending.baseline ??= this.current!.revision; stage = 'persist';
      const saved = await this.bounded(this.client.conversationModelDefaultSet(pending.choice, pending.command));
      if (!this.valid(epoch)) return;
      this.complete(pending, saved);
    } catch (cause) {
      if (this.valid(epoch)) { if (stage === 'persist' && this.pending) this.pending.unanswered = true; this.failed(stage, cause); }
    } finally {
      if (epoch === this.epoch) {
        this.working = false;
        // Drain only new intent promoted by a successful receipt, never retry an uncertain failure.
        if (this.pending && !this.error && !this.pending.unanswered) void this.run();
      }
    }
  }
}
