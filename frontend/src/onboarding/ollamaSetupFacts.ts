import type { LocalModelSnapshot, LocalModelSetupState } from '../bridge/generated/onboardingLocal.gen';
import type { OllamaSetupJob } from '../bridge/onboardingLocalClient';

export const ollamaSetupConfigurationError = (reply?: LocalModelSnapshot): string =>
  (reply as (LocalModelSnapshot & { readonly configuration_error?: string }) | undefined)?.configuration_error ?? '';
export const setupJobNeedsReview = (job: OllamaSetupJob): boolean =>
  !job.effect_acknowledged && (job.effect_state === 'intent' || job.effect_state === 'unconfirmed' || (job.job_state === 'interrupted' && Boolean(job.effect_phase)));
export const setupJobPersistencePending = (job: OllamaSetupJob): boolean => job.persistence_in_flight || job.operation.cause === 'persistence_unconfirmed';
export const ollamaSetupReady = (state: LocalModelSetupState | undefined): boolean => state?.daemon_state === 'reachable' && state.embedding_state === 'present' && Boolean(state.digest);
export const ollamaSetupRunning = (reply?: LocalModelSnapshot): boolean => reply?.operation?.kind === 'embedding_setup' && ['queued', 'running'].includes(reply.operation.status);
export function ollamaSetupAction(state: LocalModelSetupState | undefined): 'install' | 'pull' | 'start' | undefined {
  if (!state || ollamaSetupReady(state) || String(state.embedding_state) === 'remote') return undefined;
  if (state.daemon_state === 'reachable' && state.embedding_state === 'missing') return 'pull';
  if (state.cause === 'owned_endpoint_unsupported' || state.cause === 'macos_custom_endpoint_manual') return undefined;
  if (state.daemon_state === 'unreachable' && state.install_state === 'missing' && state.install_available && state.endpoint_scope === 'local') return 'install';
  if (state.daemon_state === 'unreachable' && state.install_state === 'installed' && state.endpoint_scope === 'local') return 'start';
  return undefined;
}

// Only these bridge codes prove refusal before setup admission.
export function definiteStartRefusal(value: unknown): boolean {
  if (value === null || typeof value !== 'object' || !('code' in value)) return false;
  const code = (value as { readonly code?: unknown }).code;
  return code === 'ERR-CONFIG-STALE' || code === 'ERR-PROTOCOL-UNQUALIFIED';
}
