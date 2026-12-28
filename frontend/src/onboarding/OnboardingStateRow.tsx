/**
 * One state row: glyph, state word, label. It is the only way the conversation
 * shows a state, so no screen can narrate one instead.
 *
 * The glyph and the word both come from StatusIndicator / stateFor, so colour is
 * never the only channel and the accessible name is always present. `cause` is
 * the host's own classified refusal word when it sent one - a closed vocabulary,
 * never free text and never a sentence.
 */
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import type { PresentationState } from '../state-vocab';

export interface OnboardingStateRowProps {
  readonly state: PresentationState;
  readonly line: string;
  readonly cause?: string;
  /** 'alert' for a row a person must act on; the default 'status' does not steal focus. */
  readonly live?: 'status' | 'alert';
  /** The line says it all: the state's glyph is shown without its word. So is a state with nothing in it: "empty" tells nobody anything. */
  readonly plain?: boolean;
  /** An explicit action the operator takes after a failure; nothing is retried on its own. */
  readonly retry?: { readonly run: () => void; readonly label?: string };
}

export function OnboardingStateRow({ state, line, cause, live = 'status', plain = state.kind === 'empty', retry }: OnboardingStateRowProps) {
  return <p className={`setup__row setup__row--${state.kind}`} role={live}>
    {/* A found row says what was found in its line; the word "healthy" would certify more than discovery observed. */}
    {plain ? <span aria-hidden="true"><StatusIndicator state={state} showWord={false} className="setup__rowState" inheritColor /></span>
      : <StatusIndicator state={state} showWord={state.kind !== 'healthy'} className="setup__rowState" inheritColor />}
    <span className="setup__rowLine">{line}</span>
    {cause !== undefined && <span className="setup__rowCause">{cause}</span>}
    {retry !== undefined && <button type="button" className="setup__retry" onClick={retry.run}>{retry.label ?? 'Retry'}</button>}
  </p>;
}

export default OnboardingStateRow;
