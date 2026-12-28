import type { RefObject } from 'react';
import type { OllamaSetupController } from './useOllamaSetup';
import { ollamaSetupAction, ollamaSetupConfigurationError, ollamaSetupReady, ollamaSetupRunning } from './ollamaSetupState';
import { ollamaSetupCauseText, setupCause } from './setupDiagnostics';
import { OllamaPlace } from './OllamaPlace';
import { OnboardingStateRow } from './OnboardingStateRow';
import { stateFor } from '../state-vocab';

/** What the person pressed on this page; undefined while they pressed nothing. */
export type MemoryChoice = 'install' | 'later' | undefined;

/** What this page has to show: a question only while something is missing that Gormlin can add. */
export function memoryPage(setup: OllamaSetupController): 'running' | 'ready' | 'checking' | 'ask' | 'nothing' {
  const state = setup.reply?.setup_state;
  if (setup.starting || ollamaSetupRunning(setup.reply)) return 'running';
  if (ollamaSetupReady(state)) return 'ready';
  if (!state && !ollamaSetupConfigurationError(setup.reply)) return 'checking';
  return ollamaSetupAction(state) ? 'ask' : 'nothing';
}

/** The reason the setup started here did not finish, in the words Admin uses; undefined when it did not fail. */
export function memoryFailure(setup: OllamaSetupController, choice: MemoryChoice): string | undefined {
  if (choice !== 'install' || memoryPage(setup) === 'running' || memoryPage(setup) === 'ready') return undefined;
  if (setup.error) return setup.error;
  const operation = setup.reply?.operation;
  return operation?.status === 'failed' || operation?.status === 'interrupted' ? ollamaSetupCauseText(setupCause({ code: operation.cause || operation.status })) : undefined;
}

/** Download size of the models Gormlin knows: the layer size in the model's manifest on registry.ollama.ai, read
 * 2026-12-26 (639,150,592 bytes). A model that is not here gets no number, and neither does Ollama's own installer. */
const MODEL_SIZE: Readonly<Record<string, string>> = { 'qwen3-embedding:0.6b': 'about 640 MB' };

const STAGES: Readonly<Record<string, string>> = { install_download: 'Downloading Ollama', install_launch: 'Starting Ollama', reconnect: 'Starting Ollama', pull: 'Downloading what the search needs', verify: 'Checking that it is there' };
const MISSING = { install: 'Ollama is not installed.', pull: 'Ollama is installed. One download is missing.', start: 'Ollama is installed but not running.' } as const;
const BUTTONS = { install: 'Install Ollama', pull: 'Download it', start: 'Start Ollama' } as const;

/** Setup's one question about finding by meaning. Admin shows the same setup with its technical words (OllamaSetupPanel).
 * With a heading it is a page of its own; without one it is the offer on the first page, which says that Ollama is not
 * there. Without onLater there is no Not now: the person has chosen Ollama as their AI service. */
export function OnboardingMemoryQuestion({ setup, choice, heading, onInstall, onLater }: {
  readonly setup: OllamaSetupController; readonly choice: MemoryChoice; readonly heading?: RefObject<HTMLHeadingElement>;
  readonly onInstall: () => void; readonly onLater?: () => void;
}) {
  const page = memoryPage(setup); const state = setup.reply?.setup_state; const operation = setup.reply?.operation;
  const action = ollamaSetupAction(state); const failure = memoryFailure(setup, choice);
  const size = MODEL_SIZE[state?.configured_model ?? ''];
  const percent = operation?.stage === 'pull' && operation.total > 0 ? `, ${Math.min(100, Math.floor((operation.completed / operation.total) * 100))}%` : '';
  return <section className={heading ? 'setup__question' : 'setup__question setup__offer'} aria-label={heading ? undefined : 'Ollama'}>
    {heading ? <h2 ref={heading} tabIndex={-1}>Should Gormlin also find things by meaning?</h2>
      : page === 'ask' && <div role="status"><h3>{action && MISSING[action]}</h3></div>}
    <p>Gormlin keeps notes in its memory and finds them by exact words. It can also find them by meaning: you ask about the car, and it finds the note about the Volvo.</p>
    {page === 'checking' && <OnboardingStateRow state={stateFor(setup.error ? 'unavailable' : 'loading')}
      line={setup.error ? 'Gormlin could not check this right now. You can do it later in Admin.' : 'Checking what is already on this computer'} />}
    {failure && <OnboardingStateRow state={stateFor('failed')} line={`That did not work. ${failure}`} live="alert" />}
    {page === 'ask' && state && <>
      {action === 'install' && <p>This needs Ollama, a free program that is not on this computer yet. Gormlin can install it for you. {size ? `Ollama is downloaded, and then ${size} more for the search.` : 'Ollama is downloaded, and then a model for the search.'} Ollama then runs on this computer and does the search there.</p>}
      {action === 'pull' && <p>Ollama is already there. Only one download is missing{size ? `, ${size}` : ''}.</p>}
      {action === 'start' && <p>Ollama is already on this computer, but it is not running. Gormlin starts it and downloads what is still missing{size ? `, at most ${size}` : ''}.</p>}
      <p>You can use Gormlin without it. You can also do this later in Admin.</p>
      <details><summary>Exactly what happens</summary><ul>
        {action === 'install' && state.install_effects.map((effect) => <li key={effect}>{effect}</li>)}
        {action === 'install' && state.minimum_os && <li>Requires {state.platform === 'darwin' ? 'macOS' : state.platform} {state.minimum_os} or later.</li>}
        <li>Model for the search: {state.configured_model}</li>
      </ul></details>
      <div className="setup__actions">
        <button type="button" onClick={onInstall}>{action && BUTTONS[action]}</button>
        {onLater && <button type="button" onClick={onLater}>Not now</button>}
      </div>
    </>}
    {page === 'running' && <>
      <OnboardingStateRow state={stateFor('loading')} line={`${STAGES[operation?.stage ?? ''] ?? 'Getting ready'}${percent}`} />
      <p>You can continue. This goes on by itself while Gormlin is open.</p>
      <div className="setup__actions"><button type="button" disabled={setup.starting || setup.cancelling} onClick={() => void setup.cancel()}>Stop</button></div>
    </>}
    {page === 'ready' && <OnboardingStateRow state={stateFor('completed')} line="Ollama is running and has the model for the search." />}
    {page !== 'checking' && state && <OllamaPlace state={state} />}
  </section>;
}
