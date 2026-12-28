import { useEffect, useRef, useState } from 'react';
import type { HostClient, HostReady } from '../bridge/client';
import { useKeptTopology, type ProviderTopologyObservation } from '../admin/providerTopologyObservation';
import type { PageAccessibilityController } from './usePageAccessibilityPreference';
import type { ModelDefaultController } from './useModelDefaultPreference';
import { useOnboardingFlow } from './useOnboardingFlow';
import { useOllamaSetup } from './useOllamaSetup';
import { ollamaSetupAction } from './ollamaSetupState';
import { OnboardingProviderQuestion } from './OnboardingProviderQuestion';
import { OnboardingModelQuestion } from './OnboardingModelQuestion';
import { OnboardingAccessibilityQuestion } from './OnboardingAccessibilityQuestion';
import { memoryFailure, memoryPage, OnboardingMemoryQuestion, type MemoryChoice } from './OnboardingMemoryQuestion';
import { OnboardingStateRow } from './OnboardingStateRow';
import { OnboardingStepper } from './OnboardingStepper';
import { OnboardingReview } from './OnboardingReview';
import { designStepOf, footNote, RAIL_COPY, type DesignStep } from './onboardingSteps';
import { useOnboardingInputObservation } from './useOnboardingInputObservation';
import { usePrimaryAgentFields } from './usePrimaryAgentFields';
import { usePersonName } from './usePersonName';
import { saveSettled, useStartingModelPresence } from './useStartingModelPresence';
import { stateFor } from '../state-vocab';
import raccoon from '../assets/raccoon.svg';
import './onboarding.css';
import './setup-conversation.css';

export interface OnboardingWizardProps {
  readonly client: HostClient; readonly topology: ProviderTopologyObservation; readonly ready?: HostReady | null;
  readonly accessibility: PageAccessibilityController; readonly modelDefault: ModelDefaultController;
  /** First run is saved as in progress; unmarked while that save is still to come, which holds connecting an account. */
  readonly firstRun: { readonly inProgress: boolean; readonly unmarked: boolean };
  readonly onSkip?: () => void; readonly onOpenGormlin?: () => Promise<void> | void;
}
/** Conditional questions use the same provider/setup actions available in Admin. */
export function OnboardingWizard({ client, topology, ready, accessibility, modelDefault, firstRun, onSkip, onOpenGormlin }: OnboardingWizardProps) {
  useOnboardingInputObservation(client);
  const flow = useOnboardingFlow(client, topology, ready, modelDefault, firstRun);
  const ollama = useOllamaSetup(client);
  const primary = usePrimaryAgentFields(client, flow.step === 'model');
  const person = usePersonName(client, flow.step === 'model');
  // The accessibility answer saves and opens Review in one click: Review lists the starting model only once the saves landed.
  const starting = useStartingModelPresence(client, flow.step === 'done' && saveSettled(accessibility) && saveSettled(modelDefault),
    modelDefault.current?.route_model);
  const heading = useRef<HTMLHeadingElement>(null);
  const accessibilityEntry = useRef<number>();
  useEffect(() => {
    if (flow.step === 'ollama') ollama.read();
    // Every visit requests a current check, even when an earlier read was ready.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flow.step]);
  useEffect(() => {
    if (flow.step === 'accessibility') { accessibilityEntry.current = accessibility.version; accessibility.read(); }
    else accessibilityEntry.current = undefined;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flow.step]);
  const [memoryChoice, setMemoryChoice] = useState<MemoryChoice>();
  const memory = memoryPage(ollama);
  // Nothing is missing, or nothing Gormlin can add: there is no question. A setup started here stays on the page to its end.
  // Not now on the first page answers it too.
  const memoryLeftOut = flow.step === 'ollama' && memoryChoice !== 'install' && (memoryChoice === 'later' || memory === 'ready' || memory === 'nothing');
  useEffect(() => { if (memoryLeftOut) flow.finishOllama(memoryChoice === 'later' ? 'later' : `left_out_${memory}`); }, [flow, memory, memoryChoice, memoryLeftOut]);
  const installMemory = () => {
    const action = ollamaSetupAction(ollama.reply?.setup_state); if (!action) return;
    setMemoryChoice('install'); void ollama.start({ setup_action: action });
  };
  // The first page says that Ollama is missing and offers to install it. Not now takes the offer away, until the person
  // chooses Ollama as their AI service: then it is the way there.
  const ollamaChosen = !flow.compat.kind && flow.account.chosen && flow.account.route.id === 'ollama-local';
  const ollamaAction = ollamaSetupAction(ollama.reply?.setup_state);
  const offerOllama = memoryChoice === 'install' ? memory !== 'nothing' && memory !== 'checking'
    : memory === 'ask' && ollamaAction !== 'pull' && (memoryChoice === undefined || ollamaChosen);
  // Ollama came up through the setup started here: the choice of Ollama is read again, once.
  const ollamaUp = ollamaChosen && memoryChoice === 'install' && ollama.reply?.setup_state?.daemon_state === 'reachable';
  useEffect(() => { if (ollamaUp) void flow.account.recheck();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ollamaUp]);
  const accessibilityCurrent = accessibilityEntry.current !== undefined && accessibility.version > accessibilityEntry.current;
  useEffect(() => { heading.current?.focus({ preventScroll: true }); }, [flow.step, accessibilityCurrent]);
  useEffect(() => {
    if (flow.step === 'accessibility' && accessibilityCurrent && accessibility.preference !== '') flow.answerAccessibility();
  }, [flow, accessibilityCurrent, accessibility.preference]);
  const designStep = designStepOf(flow.step);
  // Another service picked in the list does not disconnect the account that is there.
  const anyConnected = (useKeptTopology(topology).view?.accounts.length ?? 0) > 0 || flow.connected !== null;
  const pendingReview = (memoryFailure(ollama, memoryChoice) ? 1 : 0) + (starting.presence === 'absent' ? 1 : 0);
  // The page's own two buttons are the answer; Continue is for the pages without a question.
  const asking = flow.step === 'ollama' && memory === 'ask';
  // Going to another step, or leaving setup, ends a Continue that still waits for its saves.
  const visit = useRef(0);
  useEffect(() => () => { visit.current += 1; }, []);
  const goto = (step: DesignStep) => { visit.current += 1; if (step === 'AI service') flow.back(); else flow.toModel(); };
  // The names and level are written first; the starting model is saved only once they are confirmed. An invalid
  // person name holds Continue (below), so no write starts that the name would then leave half done.
  // It goes on with the model that is chosen then, not with the one from the moment it was pressed.
  const chosen = useRef(flow.continueModel); chosen.current = flow.continueModel;
  const continueModel = async () => {
    const mine = visit.current;
    if (!await primary.save() || mine !== visit.current) return;
    if (await person.save() && mine === visit.current) chosen.current();
  };
  const continueAction = flow.step === 'provider' ? () => void flow.continueProvider()
    : flow.step === 'model' ? () => void continueModel() : flow.step === 'ollama' ? () => flow.finishOllama(`continued_${memory}`)
      : () => { void onOpenGormlin?.(); };
  const label = flow.step === 'done' ? 'Open Gormlin'
    : flow.step === 'provider' && !flow.compat.kind && flow.account.route.id === 'openai-chatgpt' && !flow.chosenAccount ? 'Continue with ChatGPT' : 'Continue';
  const disabled = flow.step === 'provider' ? flow.busy || !flow.canContinueProvider
    : flow.step === 'model' ? !flow.modelId || !flow.models.observed || primary.saving || person.saving || person.problem !== ''
      : flow.step !== 'ollama' && (onOpenGormlin === undefined || modelDefault.persisting);
  // Continue and Cancel lose the focus when they are switched off or go. Once Continue can be pressed again, a person
  // whose place was lost that way is on it.
  const continueButton = useRef<HTMLButtonElement>(null), wasDisabled = useRef(disabled);
  useEffect(() => {
    if (wasDisabled.current && !disabled && document.activeElement === document.body) continueButton.current?.focus();
    wasDisabled.current = disabled;
  }, [disabled]);
  // Setup ends only with the chosen model saved; Skip does not wait for it.
  const modelWait = flow.step !== 'done' || !modelDefault.persisting ? '' : modelDefault.error ? 'The starting model is not saved yet' : 'Saving the starting model';
  return <div className="onboarding setup" aria-label="Gormlin first-run setup">
    <aside className="onboarding__rail">
      <img className="onboarding__mark" src={raccoon} alt="" />
      <h1>{RAIL_COPY[designStep].title}</h1>
      <p>{RAIL_COPY[designStep].body}</p>
      <OnboardingStepper current={designStep} onGoto={goto} />
      <div className="onboarding__skipNote"><strong>SKIPPABLE</strong>
        <p>{anyConnected ? 'You can do all of this later in Admin. What you connected stays connected.' : 'You can do all of this later in Admin. Gormlin cannot answer you until an AI service is connected.'}</p></div>
    </aside>
    <main className="onboarding__main">
      <div className="onboarding__content">
        {flow.error && <OnboardingStateRow state={stateFor('failed')} line={flow.error} live="alert" retry={{ run: flow.retry }} />}
        {!flow.compat.kind && flow.account.connectError && <OnboardingStateRow state={flow.account.connectErrorState ?? stateFor('failed')} line={flow.account.connectError} live="alert" />}
        {modelDefault.error && <OnboardingStateRow state={stateFor('unavailable')} line={modelDefault.error} live="alert" retry={{ run: modelDefault.read, label: 'Try again' }} />}
        {modelDefault.persisting && !modelDefault.error && <OnboardingStateRow state={stateFor('loading')} line="Saving the starting model" />}
        {flow.step === 'provider' && <OnboardingProviderQuestion account={flow.account} compat={flow.compat} busy={flow.busy} heading={heading} selectedAccount={flow.chosenAccount}
          otherAccounts={flow.existingAccounts} onSetUpAnother={flow.declineExisting} onVerify={() => void flow.continueProvider()} canVerify={flow.canContinueProvider}
          ollamaOffer={offerOllama ? <OnboardingMemoryQuestion setup={ollama} choice={memoryChoice} onInstall={installMemory}
            onLater={ollamaChosen ? undefined : () => { setMemoryChoice('later'); heading.current?.focus({ preventScroll: true }); }} /> : undefined} />}
        {flow.step === 'model' && <>
          <OnboardingModelQuestion route={flow.compat.kind ? { label: flow.compat.controller.values.displayName || 'Host' } : flow.account.route} models={flow.models} modelId={flow.modelId} busy={false} onModel={flow.setModelId} primary={primary} person={person} heading={heading} />
          {flow.route && flow.route.execution_modes.length > 1 && <label>Execution mode<select value={flow.mode}
            onChange={(event) => flow.setMode(event.target.value as typeof flow.mode)}>{flow.route.execution_modes.map((mode) => <option key={mode} value={mode}>{mode === 'ordinary' ? 'Chat' : 'Native agent'}</option>)}</select></label>}
        </>}
        {flow.step === 'ollama' && !memoryLeftOut && <OnboardingMemoryQuestion setup={ollama} choice={memoryChoice} heading={heading}
          onInstall={installMemory} onLater={() => { setMemoryChoice('later'); flow.finishOllama('later'); }} />}
        {flow.step === 'accessibility' && (accessibilityCurrent && accessibility.preference === ''
          ? <OnboardingAccessibilityQuestion preference={accessibility} heading={heading} onAnswered={flow.answerAccessibility} />
          : <section className="setup__question"><h2 ref={heading} tabIndex={-1}>Page accessibility</h2>
            <OnboardingStateRow state={stateFor('loading')} line="Reading the current accessibility preference" />
            {accessibility.error && <OnboardingStateRow state={stateFor('unavailable')} line={accessibility.error} live="alert" retry={{ run: accessibility.read }} />}</section>)}
        {flow.step === 'done' && <section className="setup__question"><h2 ref={heading} tabIndex={-1}>What is set, and what is not</h2>
          <p className="onboarding__lede">Every line is something Gormlin observed during setup. Anything it could not observe says so rather than assuming it worked.</p>
          <OnboardingReview ollama={ollama} memoryChoice={memoryChoice} account={flow.account} starting={starting} /></section>}
      </div>
      <footer className="onboarding__footer">
        <button type="button" onClick={onSkip} disabled={onSkip === undefined}>Skip setup</button>
        <span role="status">{flow.busy ? 'Connecting…' : flow.step === 'accessibility' && accessibilityCurrent ? 'One choice left' : modelWait || (asking ? 'Your choice' : footNote(designStep, anyConnected, pendingReview))}</span>
        {!asking && (flow.step !== 'accessibility' || !accessibilityCurrent) ? <button ref={continueButton} type="button" className="onboarding__continue" onClick={continueAction} disabled={disabled}>{label}</button> : null}
      </footer>
    </main>
  </div>;
}
export default OnboardingWizard;
