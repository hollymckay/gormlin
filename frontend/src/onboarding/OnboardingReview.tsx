import type { ReactNode } from 'react';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import type { AddAccountController } from '../admin/useAddAccount';
import type { OllamaSetupController } from './useOllamaSetup';
import { memoryFailure, memoryPage, type MemoryChoice } from './OnboardingMemoryQuestion';
import { ollamaSetupAction } from './ollamaSetupState';
import { ollamaPlaceText } from './OllamaPlace';
import type { StartingModelController } from './useStartingModelPresence';

interface ReviewRow { readonly ok: boolean; readonly what: string; readonly note?: string; readonly action?: ReactNode }

const percent = (completed: number, total: number): string => total > 0 ? ` ${Math.min(100, Math.round((completed / total) * 100))}%` : '';

/** The starting model's row: shown only when its local route was listed again here. */
function startingModelRow(starting: StartingModelController): ReviewRow | null {
  if (starting.presence === 'present') return { ok: true, what: `${starting.model} is on disk`,
    note: 'This Ollama listed it just now, so the primary agent can start on it.' };
  if (starting.presence !== 'absent') return null;
  const { operation, running, error } = starting.pull;
  const note = running && operation ? `Pulling ${operation.model} onto ${operation.endpoint}${percent(operation.completed, operation.total)}.`
    : error ? error
    : operation?.status === 'failed' ? `The pull of ${operation.model} failed${operation.cause ? `: ${operation.cause}` : ''}.`
    : operation?.status === 'cancelled' ? `The pull of ${operation.model} was cancelled.`
    : starting.pulledButUnlisted && operation ? `The pull finished on ${operation.endpoint}, but this provider still does not list ${starting.model}.`
    : operation?.status === 'succeeded' ? `The pull finished on ${operation.endpoint}; checking the model list again.`
    : `The primary agent starts on ${starting.model}, which this Ollama does not have on disk.`;
  return { ok: false, what: 'No chat model pulled yet', note,
    action: running ? <button type="button" onClick={starting.pull.check}>Check pull</button>
      : <button type="button" onClick={starting.pull.start}>Pull now</button> };
}

/** Finding by meaning: what the person chose, or what is there. Nothing they declined is reported as a fault. */
function memoryRow(ollama: OllamaSetupController, choice: MemoryChoice): ReviewRow | null {
  const page = memoryPage(ollama);
  if (page === 'running') return { ok: false, what: 'Ollama is being set up for finding things by meaning.' };
  if (page === 'ready') return { ok: true, what: 'Gormlin finds things in its memory by exact words and by meaning. Ollama is running and has the model for it.', note: ollamaPlaceText(ollama.reply?.setup_state) };
  const failure = memoryFailure(ollama, choice);
  if (failure) return { ok: false, what: 'The search setup did not finish. You can try again later in Admin.', note: failure };
  const state = ollama.reply?.setup_state;
  if (choice !== 'later' && ollamaSetupAction(state) === 'start') return { ok: false, what: 'Ollama is installed but not running. Until it runs, Gormlin finds things in its memory by exact words only.',
    note: ollamaPlaceText(state), action: <button type="button" onClick={() => void ollama.start({ setup_action: 'start' })}>Start Ollama</button> };
  if (choice === undefined && (!state || state.embedding_state === 'remote')) return null;
  return { ok: true, what: `${choice === 'later' ? 'You chose not now: ' : ''}Gormlin finds things in its memory by exact words. You can add finding by meaning later in Admin.` };
}

/** A row exists only for something a read in this flow observed. Nothing is assumed about what was not read. */
function reviewRows(ollama: OllamaSetupController, memoryChoice: MemoryChoice, account: AddAccountController, starting: StartingModelController): ReviewRow[] {
  const rows: ReviewRow[] = [];
  const memory = memoryRow(ollama, memoryChoice);
  if (memory) rows.push(memory);
  const model = startingModelRow(starting);
  if (model) rows.push(model);
  if (account.route.id === 'openai-codex' && account.screen.source && account.screen.state.kind === 'healthy') rows.push({ ok: true, what: 'Codex CLI found',
    note: 'Gormlin can invoke it. Whether your subscription is active is between you and the CLI — the first request will tell you.' });
  return rows;
}

export interface OnboardingReviewProps {
  readonly ollama: OllamaSetupController;
  readonly memoryChoice: MemoryChoice;
  readonly account: AddAccountController;
  readonly starting: StartingModelController;
}

/** The Review card: one row per observed fact, with the note saying what that observation does and does not show. */
export function OnboardingReview({ ollama, memoryChoice, account, starting }: OnboardingReviewProps) {
  const rows = reviewRows(ollama, memoryChoice, account, starting);
  // With no observed fact there is nothing to review: no card is drawn rather than one that says so.
  if (rows.length === 0) return null;
  return <div className="onboarding__checks">
    {rows.map((row) => <div key={row.what} className={`onboarding__checkRow onboarding__checkRow--${row.ok ? 'ok' : 'warn'}`}>
      <StatusIndicator state={stateFor(row.ok ? 'completed' : 'pending')} showWord={false} inheritColor />
      <div className="onboarding__checkCopy"><strong>{row.what}</strong>{row.note && <p role={row.action ? 'status' : undefined}>{row.note}</p>}</div>
      {row.action}
    </div>)}
  </div>;
}
