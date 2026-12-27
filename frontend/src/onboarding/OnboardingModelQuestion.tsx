/**
 * Step 2, "Which model do you want to start with?": the primary agent's starting model, its
 * display name, what it should call the person, and the default thinking level. The two names sit
 * side by side because they are the two halves of who is talking to whom; the person's is optional.
 *
 * The provider listed these models; nobody types a model id. The first model a new
 * conversation fits is selected so the person can simply continue; a model the host
 * found too small stays in the list, marked, and can still be chosen. When every model
 * is too small nothing is selected and one line says why. A listing the host could not
 * make is one state row with its own cause word - never an invented list and never a
 * sentence about what the control will not do. The name and the level are shown only
 * after the host's own values were read (usePrimaryAgentFields).
 */
import type { RefObject } from 'react';
import { OnboardingStateRow } from './OnboardingStateRow';
import { preferredChoice, type RouteModels } from './useRouteModels';
import type { PrimaryAgentFields } from './usePrimaryAgentFields';
import type { PersonNameField } from './usePersonName';
import type { ProviderRoute } from '../providers/providerRoutes';
import { stateFor } from '../state-vocab';
import { modelInventoryReuseText } from '../bridge/modelInventoryText';
import { causeWords } from './onboardingCauseWords';

export interface OnboardingModelQuestionProps {
  readonly route: Pick<ProviderRoute, 'label'>;
  readonly models: RouteModels;
  readonly modelId: string;
  readonly busy: boolean;
  readonly onModel: (id: string) => void;
  readonly primary: PrimaryAgentFields;
  readonly person: PersonNameField;
  readonly heading: RefObject<HTMLHeadingElement>;
}

const LEDE = 'Your primary agent starts on this model. Change it any time.';
/** Setup says where notes about the person are kept only when it routed the about role there. */
const personHelp = (aboutDatabase: string): string => aboutDatabase
  ? `Optional; your agents will call you by this name and keep their notes about you in a memory database called ${aboutDatabase}.`
  : 'Optional; your agents will call you by this name.';
/** The design's levels. A saved value outside them stays selectable so it is never silently replaced. */
const LEVELS = ['minimal', 'low', 'medium', 'high', 'max'];
const levelLabel = (level: string): string => level === 'provider_default' ? 'Model default' : level;

export function OnboardingModelQuestion({ route, models, modelId, busy, onModel, primary, person, heading }: OnboardingModelQuestionProps) {
  const empty = models.observed && models.choices.length === 0;
  const noneFits = models.choices.length > 0 && preferredChoice(models.choices) === '';
  // Setup itself starts two reads of a new account's list; that the second joined the first tells a person nothing.
  const reuseNote = models.inventory && models.inventory.served_from !== 'coalesced' ? modelInventoryReuseText(models.inventory) : undefined;
  const levels = primary.level && !LEVELS.includes(primary.level) ? [primary.level, ...LEVELS] : LEVELS;
  const locked = busy || primary.saving || person.saving;
  const agentName = primary.name.trim() || 'your agent';
  return <section className="setup__question">
    <h2 ref={heading} tabIndex={-1}>Which model do you want to start with?</h2>
    <p className="onboarding__lede">{LEDE}</p>
    {models.listing && <OnboardingStateRow state={stateFor('loading')} line={`Listing ${route.label} models`} />}
    {reuseNote && <p role="status">{reuseNote}</p>}
    {models.stale && <p role="status">Provider settings changed since these models were read. Refresh models to update the list.</p>}
    <button type="button" disabled={models.listing} onClick={models.refresh}>Refresh models</button>
    {!models.listing && models.failure !== null && <OnboardingStateRow state={stateFor('unavailable')}
      line={models.failure === 'account_removed'
        ? `Selected model ${modelId || '(unknown)'} unavailable: its provider was removed. Choose another provider and model.`
        : `No ${route.label} model list`} cause={models.failure === 'account_removed' ? undefined : causeWords(models.failure)} live="alert" />}
    {!models.listing && empty && <OnboardingStateRow state={stateFor('empty')} line={models.inventory?.models.length ? 'No chat models available on this connection' : `${route.label} listed no models`} />}
    {!models.listing && noneFits && <p role="status">None of these models can hold a new conversation without summarising it first.</p>}
    {primary.error && <OnboardingStateRow state={stateFor(primary.loaded ? 'failed' : 'unavailable')} line={primary.error} live="alert"
      retry={{ run: primary.loaded ? () => void primary.save() : primary.read }} />}
    {primary.saving && <OnboardingStateRow state={stateFor('loading')} line="Saving the primary agent" />}
    {person.error && <OnboardingStateRow state={stateFor(person.loaded ? 'failed' : 'unavailable')} line={person.error} live="alert"
      retry={{ run: person.loaded ? () => void person.save() : person.read }} />}
    <div className="onboarding__agentGrid">
      {primary.loaded && <div className="setup__field onboarding__agentField onboarding__agentField--name">
        <label htmlFor="setup-agent-name">Display name</label>
        <input id="setup-agent-name" value={primary.name} disabled={locked} maxLength={128} autoComplete="off"
          onChange={(event) => primary.setName(event.target.value)} />
      </div>}
      {person.loaded && <div className="setup__field onboarding__agentField onboarding__agentField--person">
        <label htmlFor="setup-person-name">{`What should ${agentName} call you?`}</label>
        <input id="setup-person-name" value={person.value} disabled={locked} autoComplete="nickname" spellCheck={false}
          aria-invalid={person.problem ? true : undefined} aria-describedby="setup-person-name-help setup-person-name-problem"
          onChange={(event) => person.setValue(event.target.value)} />
        <small id="setup-person-name-help">{personHelp(person.aboutDatabase)}</small>
        <small id="setup-person-name-problem" className="onboarding__fieldProblem" aria-live="polite">{person.problem}</small>
      </div>}
      {!models.listing && models.choices.length > 0 && <div className="setup__field onboarding__agentField onboarding__agentField--model">
        <label htmlFor="setup-model">Model</label>
        <select id="setup-model" value={modelId} disabled={locked} onChange={(event) => onModel(event.target.value)}>
          {!modelId && <option value="" disabled>Choose a model</option>}
          {models.choices.map((choice) => <option key={choice.id} value={choice.id}>
            {choice.tooSmall ? `${choice.label} (window too small)` : choice.label}
          </option>)}
        </select>
      </div>}
      {primary.loaded && <div className="setup__field onboarding__agentField">
        <label htmlFor="setup-thinking-level">Default thinking level</label>
        <select id="setup-thinking-level" value={primary.level} disabled={locked} aria-describedby="setup-thinking-level-help"
          onChange={(event) => primary.setLevel(event.target.value)}>
          {levels.map((level) => <option key={level} value={level}>{levelLabel(level)}</option>)}
        </select>
        <small id="setup-thinking-level-help">{primary.ownLevel
          ? `${primary.name.trim() || 'The primary agent'} sets its own level, ${levelLabel(primary.ownLevel)}; agents that set none use this.`
          : 'minimal, low, medium, high, max.'}</small>
      </div>}
    </div>
  </section>;
}

export default OnboardingModelQuestion;
