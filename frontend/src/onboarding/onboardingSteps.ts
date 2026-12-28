import type { OnboardingStep } from './useOnboardingFlow';

/** The three steps the design shows. The flow's own steps group under them. */
export type DesignStep = 'AI service' | 'Primary agent' | 'Review';
export const DESIGN_STEPS: readonly DesignStep[] = ['AI service', 'Primary agent', 'Review'];

/** The provider choice is AI service; the starting model is the Primary agent; setup checks, accessibility and the finish are Review. */
export function designStepOf(step: OnboardingStep): DesignStep {
  return step === 'provider' ? 'AI service' : step === 'model' ? 'Primary agent' : 'Review';
}

export const RAIL_COPY: Readonly<Record<DesignStep, { readonly title: string; readonly body: string }>> = {
  'AI service': { title: 'Connect your AI', body: 'Gormlin needs an AI service to answer you. One is enough.' },
  'Primary agent': { title: 'Your primary agent', body: 'One agent answers you directly. Name it, say what it should call you, and pick the model it starts on.' },
  Review: { title: 'Before you start', body: 'A list of what was actually observed, so you know what will work before you find out the hard way.' },
};

/** The footnote left of the primary action. `pending` counts the review items that need a person's action. */
export function footNote(step: DesignStep, providerConnected: boolean, goesOnWith: string | undefined, pending: number): string {
  if (step === 'AI service') return goesOnWith ? `Connected. Continue uses ${goesOnWith}` : providerConnected ? 'Connected' : 'Nothing connected yet';
  if (step === 'Primary agent') return 'Everything below has a default';
  if (pending === 0) return 'Nothing needs doing first';
  return pending === 1 ? '1 thing worth doing first' : `${pending} things worth doing first`;
}
