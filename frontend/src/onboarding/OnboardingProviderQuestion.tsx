/**
 * Step 1, "Which AI service do you have?": one is chosen from a list. Nothing is chosen, and no state
 * is shown, until the person picks.
 *
 * One dropdown picks one route; the screen reports what the host saw for it. The
 * route's own state row and its detection pill are the only observations shown.
 * Nothing here asks the person a fact about their own machine.
 *
 * Installation requires a consent panel. Claude sign-in launches directly when
 * the operator selects that action.
 */
import type { ReactNode, RefObject } from 'react';
import type { AddAccountController } from '../admin/useAddAccount';
import { ClaudeCodeConsentPanel } from './ClaudeCodeConsentPanel';
import { OnboardingAPIKeyField } from './OnboardingAPIKeyField';
import { OnboardingStateRow } from './OnboardingStateRow';
import { SignInWaitRow } from './SignInWaitRow';
import { KeySourceChoice } from './KeySourceChoice';
import { CodexInstallPanel } from './CodexInstallPanel';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { PROVIDER_ROUTE_CHOICES, type ProviderRouteId } from '../providers/providerRoutes';
import { CompatHostForm } from '../admin/CompatHostForm';
import type { CompatHostKind } from '../bridge/compatConnect';
import type { CompatConnectController } from '../admin/useCompatConnect';
import '../admin/providerAccounts.css';
import '../admin/compatHost.css';
import { providerKeyGuidance } from '../providers/providerKeyGuidance';
import { stateFor } from '../state-vocab';

export interface OnboardingProviderQuestionProps {
  readonly account: AddAccountController;
  /** The OpenAI-compatible hosts: the same Admin form and connect path, chosen from this list. */
  readonly compat: { readonly controller: CompatConnectController; readonly kind: CompatHostKind | null; readonly choose: (kind: CompatHostKind) => void };
  readonly busy: boolean;
  readonly heading: RefObject<HTMLHeadingElement>;
  /** The existing account Continue keeps (the saved default's, or a healthy one the graph already holds). */
  readonly selectedAccount?: string;
  /** How many healthy accounts the graph holds for this provider route. */
  readonly otherAccounts?: number;
  /** Turns the offered existing account down, so the route's own connect form shows. */
  readonly onSetUpAnother?: () => void;
  /** Runs the same connect as Continue; the key field's Verify button calls it. */
  readonly onVerify?: () => void;
  readonly canVerify?: boolean;
  /** Says that Ollama is missing and offers to install it; undefined when there is nothing to offer. */
  readonly ollamaOffer?: ReactNode;
}

/** Claude Code's install is long-running, so its Run control says what it starts. */
const RUN_LABEL = 'Run the install';
const PANEL_TITLE = 'Install Claude Code';
/** Select values for the OpenAI-compatible hosts are the preset kind behind this prefix; route ids never carry it. */
const COMPAT_PREFIX = 'compat:';
const LEDE = 'Pick the one you already use. You can add more later.';
const OLLAMA_BODY = 'Runs on hardware you already own. Reasoning is supported, and the memory palace needs an Ollama embedding model whichever other providers you add.';
const GEMINI_BODY = 'API key only. Thinking is supported end to end.';
const ANTHROPIC_BODY = 'Claude models via API key, or via the local Claude CLI for subscription billing. Reasoning delivery differs between those two routes on some models — if that matters to your work, test it before you rely on it.';

export function OnboardingProviderQuestion({ account, compat, busy, heading, selectedAccount, otherAccounts = 0, onSetUpAnother, onVerify, canVerify = false, ollamaOffer }: OnboardingProviderQuestionProps) {
  const { route, setup } = account;
  const hosts = compat.controller.presets;
  const panelOpen = setup.panel !== 'none' || account.codexInstall.panelOpen;
  const nothingChosen = !compat.kind && !account.chosen;
  return <section className="setup__question">
    <h2 ref={heading} tabIndex={-1}>Which AI service do you have?</h2>
    <p className="onboarding__lede">{LEDE}</p>
    <div className="setup__field">
      <label htmlFor="setup-provider-route">AI service</label>
      <select id="setup-provider-route" value={nothingChosen ? '' : compat.kind ? `${COMPAT_PREFIX}${compat.kind}` : route.id}
        disabled={busy || setup.busy || panelOpen || compat.controller.connecting}
        onChange={(event) => {
          const value = event.target.value;
          if (value.startsWith(COMPAT_PREFIX)) compat.choose(value.slice(COMPAT_PREFIX.length) as CompatHostKind);
          else account.setRoute(value as ProviderRouteId);
        }}>
        {nothingChosen && <option value="" disabled>Choose one</option>}
        {PROVIDER_ROUTE_CHOICES.map((item) => <option key={item.id} value={item.id}>{item.label}</option>)}
        {hosts && <optgroup label="OpenAI-compatible hosts">
          {hosts.map((host) => <option key={host.kind} value={`${COMPAT_PREFIX}${host.kind}`}>{host.label}</option>)}
        </optgroup>}
      </select>
      {!nothingChosen && <span className={`onboarding__chip onboarding__chip--${compat.kind ? 'metered' : route.cost.kind}`}>{compat.kind ? 'Billed by the host' : route.cost.text}</span>}
    </div>
    {compat.kind && !selectedAccount && <CompatHostForm compat={compat.controller} embedded />}
    {compat.kind && selectedAccount && <p>Current account: <strong>{selectedAccount}</strong>. Continue keeps this exact account and provider route.</p>}
    {!compat.kind && selectedAccount && <ExistingAccountChoice label={selectedAccount} count={otherAccounts} busy={busy} onSetUpAnother={onSetUpAnother} />}
    {!nothingChosen && !compat.kind && !selectedAccount && <OnboardingRouteBody account={account} busy={busy} onVerify={onVerify} canVerify={canVerify} ollamaOffered={Boolean(ollamaOffer)} />}
    {ollamaOffer}
    {!nothingChosen && compat.controller.presetFailure && !hosts && <p className="providerAccounts__meta" role="status">
      OpenAI-compatible hosts are not listed: the presets could not be read ({compat.controller.presetFailure}). <button type="button" onClick={compat.controller.retryPresets}>Try again</button></p>}
  </section>;
}

/** An account this provider already has is the answer: Continue keeps it and goes on to the model. The route's
 * discovery screen (which would only report that sign-in as already enrolled) is not shown. */
function ExistingAccountChoice({ label, count, busy, onSetUpAnother }: { readonly label: string; readonly count: number; readonly busy: boolean;
  readonly onSetUpAnother?: () => void }) {
  return <>
    <OnboardingStateRow state={stateFor('healthy')} line={`Use ${label}`} />
    <p>This account is already set up. Continue keeps this exact account and provider route.{count > 1 ? ` ${count} accounts for this provider exist; Admin › Providers lists them all.` : ''}</p>
    {onSetUpAnother && <div className="setup__actions">
      <button type="button" disabled={busy} onClick={onSetUpAnother}>Set up a different account</button>
    </div>}
  </>;
}

/** The detection pill: the address the host reached, or the Codex CLI it found. It states what was observed and nothing more. */
function detectedWords(routeId: ProviderRouteId, endpoint: string | undefined): string | undefined {
  if (routeId === 'openai-codex') return 'codex CLI found';
  return endpoint ? `detected at ${endpoint}` : undefined;
}

/** Everything the question shows for a route Gormlin discovers or takes a key for. */
function OnboardingRouteBody({ account, busy, onVerify, canVerify, ollamaOffered }: { readonly account: AddAccountController; readonly busy: boolean;
  readonly onVerify?: () => void; readonly canVerify: boolean; readonly ollamaOffered: boolean }) {
  const { route, screen, setup, apiKeys } = account;
  const guidance = account.keyGuidance ? providerKeyGuidance[account.keyGuidance] : undefined;
  const panelOpen = setup.panel !== 'none' || account.codexInstall.panelOpen;
  const detected = screen.source && screen.state.kind === 'healthy' ? detectedWords(route.id, screen.source.endpoint) : undefined;
  const signingIn = route.id === 'openai-chatgpt' && account.connecting;
  // The offer to install Ollama says what is missing and does it here, so the row and the download link step aside.
  const offered = ollamaOffered && route.id === 'ollama-local' && !screen.source;
  return <>
    {signingIn ? <SignInWaitRow /> : !offered && <OnboardingStateRow state={screen.state} line={screen.line} cause={screen.cause} />}
    {detected && <span className="onboarding__detection onboarding__detection--healthy">
      <StatusIndicator state={stateFor('healthy')} showWord={false} inheritColor />{detected}
    </span>}
    {route.id === 'ollama-local' ? <p>{OLLAMA_BODY}</p> : account.ollamaLine && <p>{account.ollamaLine}</p>}
    {route.id === 'gemini-api' && <p>{GEMINI_BODY}</p>}
    {route.id === 'openai-chatgpt' && !signingIn && <p>Continue opens your external browser to authorize your ChatGPT account for Gormlin. There is no time limit: take as long as you need.</p>}
    {(route.id === 'claude-subscription' || route.id === 'claude-api') && <p>{ANTHROPIC_BODY}</p>}
    {account.keyChoiceOffered && <KeySourceChoice value={account.keyChoice} onChange={account.setKeyChoice}
      disabled={busy} className="setup__field" />}
    {account.route.id === 'openai-codex' && screen.source && <p>{account.codexSignInLine}</p>}
    {screen.link !== undefined && !offered && <p className="setup__link">
      <a href={screen.link.url} target="_blank" rel="noreferrer">{screen.link.label}</a>
    </p>}

    {/* Key guidance is mandatory wherever a paste field appears: the placeholder shows the shape, and the key page is linked beside the field. */}
    {screen.pasteKey && route.apiKeyProvider !== undefined && guidance !== undefined && <OnboardingAPIKeyField
      provider={route.apiKeyProvider} label="API key" placeholder={guidance.placeholder} keyPageUrl={guidance.url}
      controller={apiKeys} describedBy="setup-key-state" disabled={busy}
      onVerify={screen.controls.includes('verify-key') ? onVerify : undefined} verifyDisabled={busy || !canVerify} />}

    {account.codexInstall.panelOpen && <CodexInstallPanel installer={account.codexInstall} />}

    {setup.panel === 'install' && <ClaudeCodeConsentPanel title={PANEL_TITLE}
      commandLine={setup.commandLine}
      state={setup.progress?.state} line={setup.progress?.line} cause={setup.progress?.cause}
      busy={setup.busy} runLabel={RUN_LABEL}
      onRun={() => void account.runSetupCommand()} onCancel={setup.close} />}

    {!panelOpen && setup.progress !== null && <OnboardingStateRow state={setup.progress.state}
      line={setup.progress.line} cause={setup.progress.cause} />}

    {!panelOpen && <div className="setup__actions">
      {screen.controls.includes('install') && <button type="button" className="setup__primary"
        disabled={busy || setup.busy} onClick={account.route.id === 'openai-codex' ? account.codexInstall.open : setup.openInstall}>Install {account.route.id === 'openai-codex' ? 'Codex' : 'Claude Code'}</button>}
      {screen.controls.includes('sign-in') && <button type="button" className="setup__primary"
        disabled={busy || setup.busy} onClick={() => void setup.launchSignIn()}>Sign in</button>}
      {screen.controls.includes('choose-file') && <button type="button"
        disabled={busy || account.filePickPending} onClick={account.pickFile}>Choose a different file</button>}
      {screen.controls.includes('check-again') && <button type="button"
        disabled={busy || setup.busy} onClick={() => void account.recheck()}>Check again</button>}
    </div>}
    {account.connecting && <button type="button" disabled={account.cancelPending}
      onClick={() => void account.cancelConnect()}>{account.cancelPending ? 'Requesting cancellation…' : 'Cancel connection'}</button>}
    {account.filePickError && <OnboardingStateRow state={stateFor('failed')}
      line={account.filePickError} live="alert" />}
    {account.connectHold && <OnboardingStateRow state={stateFor('holding')}
      line={account.connectHold} live="status" />}
  </>;
}

export default OnboardingProviderQuestion;
