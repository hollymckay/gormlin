import type { LocalModelSetupState } from '../bridge/generated/onboardingLocal.gen';

/** Where the Ollama of this computer is, and what Gormlin does with it. The host names no place for an Ollama it does not start. */
export const ollamaPlaceText = (state: LocalModelSetupState | undefined): string | undefined => state?.install_place
  ? `Ollama is in ${state.install_place}. If it is not running when Gormlin starts, Gormlin starts it.` : undefined;

export function OllamaPlace({ state }: { readonly state: LocalModelSetupState }) {
  const text = ollamaPlaceText(state);
  return text ? <p>{text}</p> : null;
}
