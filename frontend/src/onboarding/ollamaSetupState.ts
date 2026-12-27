import type { HostClient, HostReady } from '../bridge/client';
import type { LocalModelSnapshot } from '../bridge/generated/onboardingLocal.gen';
import type { OllamaSetupConsent, OllamaSetupJob, OllamaSetupResource } from '../bridge/onboardingLocalClient';
import type { UIEventInput } from '../bridge/uiEventClient';
import { subscribeStateTopic } from '../bridge/stateTopic';
import { ollamaSetupCauseText, setupCause } from './setupDiagnostics';
import { definiteStartRefusal, ollamaSetupConfigurationError, ollamaSetupRunning, setupJobNeedsReview, setupJobPersistencePending } from './ollamaSetupFacts';
export { ollamaSetupAction, ollamaSetupConfigurationError, ollamaSetupReady, ollamaSetupRunning, setupJobNeedsReview, setupJobPersistencePending } from './ollamaSetupFacts';

type Client = Pick<HostClient, 'readOllamaEmbeddingSetup' | 'startOllamaEmbeddingSetup' | 'cancelOllamaEmbeddingSetup' | 'listOllamaSetupJobs' | 'acknowledgeOllamaSetupJob' | 'retryOllamaSetupPersistence' | 'recoverOllamaSetupProcess' | 'subscribeEvents' | 'uiEvent' | 'lastReady' | 'hostState' | 'subscribeHostReady'>;
export interface OllamaSetupView {
  readonly reply?: LocalModelSnapshot; readonly reading: boolean; readonly starting: boolean; readonly cancelling: boolean; readonly error: string; readonly version: number;
  readonly jobs: readonly OllamaSetupJob[]; readonly jobsLoading: boolean; readonly jobsError: string; readonly jobsNextCursor?: string;
}

/** The host identity a reply belongs to; a different host or principal starts a fresh view. */
function hostScope(client: Pick<HostClient, 'lastReady' | 'hostState'>): string | undefined {
  return client.hostState() === 'host' ? readyScope(client.lastReady()) : undefined;
}
function readyScope(ready: Pick<HostReady, 'endpoint'> | null): string | undefined {
  const endpoint = ready?.endpoint;
  if (!endpoint || ![endpoint.principal_id, endpoint.endpoint_id, endpoint.host_id].every((value) => typeof value === 'string' && value.trim().length > 0)) return undefined;
  return JSON.stringify([endpoint.principal_id, endpoint.endpoint_id, endpoint.host_id]);
}

/** Host operation ownership survives panel changes; the renderer only observes. Start and Cancel act at once: nothing is
 * reserved or held, and a reply that never arrives is answered by reading the operation back, which the panel shows as it is. */
export class OllamaSetupOwner {
  private readonly client: Client;
  private readonly report: (event: UIEventInput) => void;
  private readonly mint: () => string;
  private reply?: LocalModelSnapshot;
  private operationID?: string;
  private jobs: readonly OllamaSetupJob[] = [];
  private jobsLoading = false;
  private jobsError = '';
  private jobsNextCursor?: string;
  private jobsSequence = 0;
  private scope?: string;
  private generation = 0;
  private busy = false;
  private starting = false;
  private cancelling = false;
  private refresh = false;
  private error = '';
  private version = 0;
  private epoch = 0;
  private stopReady?: () => void;
  private stopPush?: () => void;
  private stopWindow?: () => void;
  private listeners = new Set<(state: OllamaSetupView, urgent?: boolean) => void>();
  constructor(client: Client, report: (event: UIEventInput) => void, mint: () => string = () => crypto.randomUUID()) {
    this.client = client; this.report = report; this.mint = mint;
    this.scope = hostScope(client);
  }

  snapshot(): OllamaSetupView {
    return { reply: this.reply, reading: this.busy, starting: this.starting, cancelling: this.cancelling, error: this.error, version: this.version, jobs: this.jobs, jobsLoading: this.jobsLoading, jobsError: this.jobsError, jobsNextCursor: this.jobsNextCursor };
  }
  subscribe(listener: (state: OllamaSetupView, urgent?: boolean) => void): () => void {
    this.listeners.add(listener);
    this.stopReady ??= this.client.subscribeHostReady((ready) => this.readyChanged(ready, true));
    this.readyChanged(this.client.lastReady(), false);
    try { listener(this.snapshot()); } catch { this.report({ level: 'warn', event: 'ollama.setup_observer_failed', surface: 'shell' }); }
    // The host reports each change of a local model operation as one event; the setup is read when one arrives.
    this.stopPush ??= subscribeStateTopic(this.client, 'onboarding.local', () => this.read());
    // Ollama or its daemon can change outside Gormlin and the host has no event for that. There is no probe loop: the
    // setup is read when the window regains focus or becomes visible.
    if (!this.stopWindow && typeof window !== 'undefined') {
      const again = () => { if (document.visibilityState !== 'hidden') this.read(); };
      window.addEventListener('focus', again); document.addEventListener('visibilitychange', again);
      this.stopWindow = () => { window.removeEventListener('focus', again); document.removeEventListener('visibilitychange', again); };
    }
    this.read();
    let attached = true;
    return () => {
      if (!attached) return;
      attached = false; this.listeners.delete(listener);
      if (this.listeners.size) return;
      this.epoch += 1; this.jobsLoading = false; this.jobsSequence += 1;
      this.stopReady?.(); this.stopReady = undefined; this.stopPush?.(); this.stopPush = undefined; this.stopWindow?.(); this.stopWindow = undefined;
    };
  }
  private readyChanged(ready: Pick<HostReady, 'endpoint'> | null, urgent: boolean): void {
    const scope = this.client.hostState() === 'host' ? readyScope(ready) : undefined;
    if (scope === this.scope && (scope !== undefined || !urgent)) return;
    this.report({ level: 'info', event: 'ollama.setup_host_changed', surface: 'shell', fields: { known: scope !== undefined } });
    this.scope = scope; this.generation++; this.reply = undefined; this.operationID = undefined; this.error = '';
    this.jobsSequence++; this.jobs = []; this.jobsError = ''; this.jobsLoading = false; this.jobsNextCursor = undefined;
    try { this.publish(urgent); } finally { if (urgent) this.read(); }
  }
  private publish(urgent = false): void {
    const generation = this.generation; const state = this.snapshot();
    this.listeners.forEach((fn) => {
      if (generation !== this.generation) return;
      try { fn(state, urgent); } catch { this.report({ level: 'warn', event: 'ollama.setup_observer_failed', surface: 'shell' }); }
    });
  }
  read(): void { this.refresh = true; void this.observe(); void this.readJobs(); }

  async readJobs(cursor?: string): Promise<void> {
    if (!this.listeners.size || (cursor && this.jobsLoading)) return;
    const sequence = ++this.jobsSequence; this.jobsLoading = true; this.jobsError = ''; this.publish();
    try {
      const page = await this.client.listOllamaSetupJobs(cursor);
      if (!this.listeners.size || sequence !== this.jobsSequence) return;
      // The host is shutting down, or has not read its history yet and answers an empty, inexact page: keep the rows shown; the next change reads again.
      if (page.setup_release_pending) { this.report({ level: 'info', event: 'ollama.setup_history_deferred', surface: 'shell', cause: 'setup_release_pending' }); return; }
      if (!page.total_exact && !page.configuration_error) return;
      this.jobs = cursor ? [...this.jobs, ...page.jobs] : page.jobs; this.jobsNextCursor = page.next_cursor;
      if (page.configuration_error) {
        this.jobsError = 'Setup history is unavailable until the embedding settings can be read.';
        this.report({ level: 'warn', event: 'ollama.setup_history_failed', surface: 'shell', cause: setupCause({ code: page.configuration_error }) });
      }
    } catch (cause) {
      if (!this.listeners.size || sequence !== this.jobsSequence) return;
      this.jobsError = 'Setup history could not be read.';
      this.report({ level: 'warn', event: 'ollama.setup_history_failed', surface: 'shell', cause: setupCause(cause) });
    } finally { if (sequence === this.jobsSequence) { this.jobsLoading = false; this.publish(); } }
  }
  /** One host action on a saved setup job, then the history is read again. A failure is logged and shown as the plain message. */
  private async jobAction(name: string, job: OllamaSetupJob, send: () => Promise<unknown>, message: string): Promise<void> {
    if (!this.listeners.size || this.jobsLoading) return;
    const generation = this.generation, epoch = this.epoch; this.jobsLoading = true; this.jobsError = ''; this.publish();
    let failed = false;
    try { await send(); } catch (cause) {
      failed = true; this.report({ level: 'warn', event: `ollama.setup_job_${name}_failed`, surface: 'shell', cause: setupCause(cause), fields: { job_id: job.job_id } });
    }
    if (generation !== this.generation || epoch !== this.epoch) return;
    this.jobsLoading = false; this.refresh = true; void this.observe(); await this.readJobs();
    if (failed && generation === this.generation && epoch === this.epoch) { this.jobsError = message; this.publish(); }
  }
  async acknowledgeJob(job: OllamaSetupJob): Promise<void> {
    if (!setupJobNeedsReview(job) || setupJobPersistencePending(job)) return;
    await this.jobAction('acknowledge', job, () => this.client.acknowledgeOllamaSetupJob(job.job_id, job.version), 'Could not mark this setup as reviewed.');
  }
  async retryJobPersistence(job: OllamaSetupJob): Promise<void> {
    if (job.archived || job.persistence_in_flight || !setupJobPersistencePending(job) || ['queued', 'running'].includes(job.operation.status)) return;
    await this.jobAction('save_status', job, () => this.client.retryOllamaSetupPersistence(job.job_id, job.version), 'Could not save the setup status.');
  }
  async recoverJobProcess(job: OllamaSetupJob, resource: OllamaSetupResource): Promise<void> {
    if (job.archived || setupJobPersistencePending(job) || resource.kind !== 'process' || !resource.recovery_available || Boolean(resource.recovery_state)) return;
    await this.jobAction('process_recovery', job, () => this.client.recoverOllamaSetupProcess(job.job_id, resource.resource_id, job.version, this.mint()), 'Could not stop the setup process.');
  }

  private received(reply: LocalModelSnapshot): void {
    // The host's first setup read after boot is still running (gormlin_bugs:204), or the host is shutting down: nothing
    // to show yet. Keep the current view; the host pushes onboarding.local when that read finishes.
    const configuration = ollamaSetupConfigurationError(reply);
    if (configuration === 'setup_read_running' || configuration === 'setup_release_pending' || (reply as LocalModelSnapshot & { readonly setup_release_pending?: boolean }).setup_release_pending) return;
    if (reply.operation_error === 'operation_not_found') { this.operationID = undefined; this.refresh = true; }
    this.reply = reply; this.version += 1; this.error = '';
    if (reply.operation?.kind === 'embedding_setup') this.operationID = reply.operation.operation_id;
    const state = reply.setup_state;
    this.report({ level: reply.operation?.status === 'failed' ? 'warn' : 'info', event: 'ollama.setup_observed', surface: 'shell',
      operation_id: reply.operation?.operation_id, cause: reply.operation_error ? setupCause({ code: reply.operation_error }) : (reply.operation?.cause || state?.cause) ? setupCause({ code: reply.operation?.cause || state?.cause }) : undefined,
      fields: { revision: reply.config_revision, install: state?.install_state ?? 'absent', daemon: state?.daemon_state ?? 'absent', embedding: state?.embedding_state ?? 'absent', stage: reply.operation?.stage ?? '', status: reply.operation?.status ?? '' } });
    this.publish();
  }
  private failed(value: unknown): void {
    const cause = setupCause(value);
    this.error = ollamaSetupCauseText(cause);
    this.report({ level: 'warn', event: 'ollama.setup_observation_failed', surface: 'shell', cause, operation_id: this.operationID });
    this.publish();
  }
  private async observe(): Promise<void> {
    if (!this.listeners.size || this.busy) return;
    const epoch = this.epoch, generation = this.generation; this.busy = true; this.refresh = false; this.publish();
    const current = () => this.listeners.size > 0 && epoch === this.epoch && generation === this.generation;
    try {
      const reply = await this.client.readOllamaEmbeddingSetup(this.operationID);
      if (current()) this.received(reply);
    } catch (cause) {
      if (current()) {
        if (setupCause(cause) === 'operation_not_found') { this.operationID = undefined; this.refresh = true; }
        this.failed(cause);
      }
    } finally { this.busy = false; if (this.listeners.size && (this.refresh || epoch !== this.epoch || generation !== this.generation)) void this.observe(); else this.publish(); }
  }

  /** The click acts: the host resolves the endpoint and model from its configuration (gormlin:154 S2-35), so a read in
   * progress or an older shown state never holds it. Only a second press while this start is on its way is ignored. */
  async start(consent: OllamaSetupConsent): Promise<void> {
    if (!this.listeners.size || this.starting || ollamaSetupConfigurationError(this.reply) || ollamaSetupRunning(this.reply)) return;
    const id = this.mint(), epoch = this.epoch, generation = this.generation;
    this.operationID = id; this.starting = true; this.error = ''; this.publish();
    this.report({ level: 'info', event: 'ollama.setup_start_sent', surface: 'shell', operation_id: id, fields: { action: consent.setup_action } });
    const current = () => this.listeners.size > 0 && epoch === this.epoch && generation === this.generation;
    try {
      const reply = await this.client.startOllamaEmbeddingSetup(id, consent);
      // A durable queued admission may intentionally omit inventory. Refresh it even if its state-change push arrived late or was lost.
      if (!reply.setup_state) this.refresh = true;
      if (current()) this.received(reply); else this.refresh = true;
    } catch (cause) {
      // A reply that never arrived may follow an accepted start: the operation is read back by this command id.
      this.refresh = true; if (definiteStartRefusal(cause) && generation === this.generation) this.operationID = undefined;
      if (current()) this.failed(cause);
    } finally { this.starting = false; this.publish(); if (this.listeners.size) { void this.readJobs(); if (this.refresh || epoch !== this.epoch) void this.observe(); } }
  }

  /** Cancel does not wait for a read in progress: only a second press while one cancel is on its way is ignored. */
  async cancel(): Promise<void> {
    const id = this.reply?.operation?.operation_id;
    if (!this.listeners.size || this.cancelling || !id || !ollamaSetupRunning(this.reply)) return;
    const command = this.mint(), epoch = this.epoch, generation = this.generation;
    this.cancelling = true; this.error = ''; this.publish();
    const current = () => this.listeners.size > 0 && epoch === this.epoch && generation === this.generation;
    try {
      const reply = await this.client.cancelOllamaEmbeddingSetup(id, command);
      if (!reply.setup_state) this.refresh = true;
      if (current()) this.received(reply);
    } catch (cause) { if (current()) this.failed(cause); }
    finally { this.cancelling = false; this.refresh = true; this.publish(); if (this.listeners.size) { void this.readJobs(); void this.observe(); } }
  }
}
