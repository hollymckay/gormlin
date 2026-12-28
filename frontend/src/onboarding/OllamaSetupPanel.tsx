import { ollamaSetupCauseText, setupCause } from './setupDiagnostics';
import type { OllamaSetupController } from './useOllamaSetup';
import { ollamaSetupAction, ollamaSetupConfigurationError, ollamaSetupReady, ollamaSetupRunning } from './ollamaSetupState';
import { OllamaSetupHistory } from './OllamaSetupHistory';
import { OllamaPlace } from './OllamaPlace';
import { OnboardingStateRow } from './OnboardingStateRow';
import { stateFor } from '../state-vocab';

const stages: Readonly<Record<string, string>> = { detect: 'Checking Ollama', install_download: 'Downloading Ollama', install_launch: 'Starting Ollama', reconnect: 'Connecting to Ollama', pull: 'Pulling the embedding model', verify: 'Verifying the embedding model' };
const setupStatuses: Readonly<Record<string, string>> = { queued: 'waiting to start', running: 'running', completed: 'completed', failed: 'failed', cancelled: 'cancelled', interrupted: 'interrupted' };

/** Admin's action, permission copy and progress view; first-run setup asks in plain words (OnboardingMemoryQuestion).
 * It shows what is configured and what Ollama reports; the one button starts the offered setup, or
 * cancels the one that is running. The setup is read again on its own when the host reports a change and when this
 * window regains focus. */
export function OllamaSetupPanel({ setup }: { readonly setup: OllamaSetupController }) {
  const reply = setup.reply; const state = reply?.setup_state; const operation = reply?.operation;
  const action = ollamaSetupAction(state); const running = ollamaSetupRunning(reply); const prepared = ollamaSetupReady(state);
  const remote = String(state?.embedding_state) === 'remote';
  const canConsent = Boolean(action && reply && reply.config_revision > 0 && reply.endpoint && state?.configured_model);
  const configurationError = ollamaSetupConfigurationError(reply);
  const interrupted = operation?.kind === 'embedding_setup' && (String(operation.status) === 'interrupted' || operation.cause === 'outcome_unknown');
  const otherTarget = operation?.kind === 'embedding_setup' && !running && (Boolean(configurationError) || operation.endpoint !== reply?.endpoint || operation.model !== state?.configured_model);
  const startDisabled = setup.starting || Boolean(configurationError) || !canConsent;
  return <section className="setup__question" aria-label="Ollama embedding setup">
    <h2>Prepare Ollama embeddings?</h2>
    <p>Vector search needs an embedding-capable model on the configured Ollama server. A model listing does not test that capability.</p>
    {!state && !configurationError && <OnboardingStateRow state={stateFor('loading')} line="Checking Ollama and the configured embedding model" />}
    {configurationError && <OnboardingStateRow state={stateFor('unavailable')} line="Current embedding settings could not be read" cause="Check the embedding settings in Admin, then return to this window." live="alert" />}
    {interrupted && operation && <div role="status"><p>An earlier embedding setup was interrupted.</p>
      <p>Earlier server: <code>{operation.endpoint}</code></p><p>Earlier model: <strong>{operation.model}</strong></p></div>}
    {!interrupted && otherTarget && operation &&
      <div><p>Earlier setup: {setupStatuses[operation.status] ?? operation.status}.</p><p>Earlier server: <code>{operation.endpoint}</code></p><p>Earlier model: <strong>{operation.model}</strong></p></div>}
    {state && <>
      <p>Configured Ollama server: <code>{reply?.endpoint}</code></p>
      <p>Configured embedding model: <strong>{state.configured_model}</strong></p>
      <OnboardingStateRow state={stateFor(prepared ? 'completed' : running || setup.reading || setup.starting ? 'loading' : state.cause ? 'unavailable' : 'pending')}
        line={prepared ? 'Ollama is running and has the model' : running ? stages[operation?.stage ?? ''] ?? 'Preparing Ollama embeddings'
          : remote ? 'The configured model is routed remotely' : state.daemon_state === 'reachable' ? state.embedding_state === 'missing' ? 'The model is not listed on the configured server' : 'The model has not been observed' : state.install_state === 'missing' ? 'Ollama is not installed' : state.install_state === 'installed' ? 'Ollama is installed but not running' : 'Ollama does not answer'}
        cause={state.cause ? ollamaSetupCauseText(setupCause({ code: state.cause })) : undefined} />
      <OllamaPlace state={state} />
      {action === 'install' && <><p>Allow Gormlin to install Ollama and pull this embedding model?</p>
        <ul>{state.install_effects.map((effect, index) => <li key={index}>{effect}</li>)}</ul>
        {state.minimum_os && <p>Requires {state.platform === 'darwin' ? 'macOS' : state.platform} {state.minimum_os} or later.</p>}</>}
      {action === 'pull' && <p>Allow Gormlin to pull this model to the configured Ollama server?</p>}
      {action === 'start' && <p>Gormlin starts Ollama and pulls this embedding model if it is not there.</p>}
      {running && operation && <p role="status">{operation.status === 'queued' ? 'Waiting to start' : stages[operation.stage ?? ''] ?? 'Preparing embeddings'}
        {operation.total > 0 && operation.stage === 'pull' ? ` \u00b7 ${operation.completed} / ${operation.total} bytes` : ''}</p>}
      {operation && (operation.status === 'failed' || operation.status === 'cancelled') && <OnboardingStateRow state={stateFor(operation.status === 'failed' ? 'failed' : 'cancelled')}
        line={operation.status === 'failed' ? 'Embedding setup failed' : 'Embedding setup cancelled'} cause={operation.cause ? ollamaSetupCauseText(setupCause({ code: operation.cause })) : undefined} />}
      {state.digest && prepared && <p>The server reported a model digest; embedding capability has not been tested by this check.</p>}
    </>}
    {setup.error && <OnboardingStateRow state={stateFor('unavailable')} line={setup.error} live="alert" />}
    <OllamaSetupHistory setup={setup} />
    <div className="setup__actions">
      {running && <button type="button" aria-disabled={setup.cancelling} onClick={() => { if (!setup.cancelling) void setup.cancel(); }}>{setup.cancelling ? 'Cancelling embedding setup' : 'Cancel embedding setup'}</button>}
      {!running && action && <button type="button" className="setup__primary" aria-disabled={startDisabled} onClick={() => {
        if (startDisabled) return;
        void setup.start({ setup_action: action });
      }}>{action === 'install' ? 'Install Ollama and pull model' : action === 'pull' ? 'Pull embedding model' : 'Start Ollama'}</button>}
    </div>
  </section>;
}
