import { useCallback, useEffect, useMemo, useState } from 'react';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import type { useConversationControllers } from './useConversationControllers';
import '../primitives/target-size/target-size.css';
import './TranscriptLocalNotice.css';

/** The step before a first message: choose a model, or, with no account yet, connect one in setup. */
export interface ModelStep {
  /** What to do, as the start of a sentence. */
  readonly todo: string;
  readonly button: string;
  readonly run: () => void;
}

/** The model step of the open chat, the request that opens its model menu, and the empty chat's line while no model is chosen. */
export function useModelStep(host: Pick<ReturnType<typeof useConversationControllers>, 'active' | 'providerTopology'>, openSetup: () => void) {
  const [openRequest, setOpenRequest] = useState(0);
  const { view, error } = host.providerTopology;
  const connectFirst = view?.accounts.length === 0;
  const step = useMemo((): ModelStep => connectFirst ? { todo: 'Connect an AI service', button: 'Open setup', run: openSetup }
    : { todo: 'Choose a model', button: 'Choose a model', run: () => setOpenRequest((value) => value + 1) }, [connectFirst, openSetup]);
  const missing = host.active?.hydrated === true && host.active.modelChoiceInitialized && !host.active.selectedRouteModel && (view !== null || error !== null);
  const emptyLine = useMemo(() => missing ? <>{step.todo} to start chatting.{' '}
    <button type="button" className="gormlinTranscript__emptyAction target-size" onClick={step.run}>{step.button}</button></> : undefined, [missing, step]);
  return { step, openRequest, emptyLine };
}

/** A send that had no model: ask() shows the notice at the message box, and it goes once a model is chosen. */
export function useModelNeeded(needsModel: boolean) {
  const [shown, setShown] = useState(false);
  useEffect(() => { if (!needsModel) setShown(false); }, [needsModel]);
  const ask = useCallback(() => {
    setShown(true);
    reportActiveUIEvent({ level: 'info', event: 'composer.send.model_missing', surface: 'chat', cause: 'no_model_chosen', fields: { decision: 'not_sent', draft_kept: true } });
  }, []);
  return { shown: shown && needsModel, ask };
}

/** A Board pane has no model menu, so it gets no step and names the place instead. */
export function ModelNeededNotice({ step }: { readonly step?: ModelStep }) {
  return <div className="transcriptLocalNotice transcriptLocalNotice--info gormlinComposer__modelNeeded" role="alert">
    <span>{step?.todo ?? 'Choose a model in Chat'} first. Your message is still here.</span>
    {step && <button type="button" className="target-size" onClick={step.run}>{step.button}</button>}
  </div>;
}
