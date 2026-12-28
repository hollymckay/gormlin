import { claudeSessionOwnership } from './claudeSessionWords';
import { CodexInstallPanel } from '../onboarding/CodexInstallPanel';
import { useId } from 'react';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { providerKeyGuidance } from '../providers/providerKeyGuidance';
import { PROVIDER_ROUTE_CHOICES, type ProviderRouteId } from '../providers/providerRoutes';
import { ClaudeCodeConsentPanel } from '../onboarding/ClaudeCodeConsentPanel';
import { OnboardingStateRow } from '../onboarding/OnboardingStateRow';
import { SignInWaitRow } from '../onboarding/SignInWaitRow';
import { KeySourceChoice } from '../onboarding/KeySourceChoice';
import type { AddAccountController } from './useAddAccount';

/*
 * Add account, as the project lead's question 1: one dropdown of routes, one state row for
 * what the machine actually has, and the one control that route's next step
 * needs. It replaces the provider segmented control and the "Found on this
 * machine" source list.
 *
 * The dropdown, the row and the state words are the SHARED ones - PROVIDER_ROUTES
 * for the list, the routeScreen decision behind `account.screen`, and
 * OnboardingStateRow / ClaudeCodeConsentPanel for the row and the consent screen -
 * so Admin cannot describe the same observed machine differently from Onboarding.
 * Their `setup__` appearance is re-pointed onto Admin's own tokens in
 * providerAccounts.css rather than by forking the components.
 *
 * Admin configures the provider account. The composer owns model choice.
 *
 * A pasted key always carries its guidance - where to get it, the link, what a
 * real one looks like - and only ever connects through the provider the CHOSEN
 * ROUTE declares (addAccountRoute.ts). Codex never gets a typed field: its path
 * comes from the host's own search or the native OS file picker.
 */

const RUN_LABEL = 'Run the install';
const PANEL_TITLE = 'Install Claude Code';

export function ProviderAddAccountForm({ account, onDone }: { readonly account: AddAccountController; readonly onDone: () => void }) {
  const id = useId();
  const { screen, setup } = account;
  const panelOpen = setup.panel !== 'none' || account.codexInstall.panelOpen;
  const guidance = account.keyGuidance ? providerKeyGuidance[account.keyGuidance] : undefined;
  const keyProvider = account.apiKeyProvider;
  const keyStatus = keyProvider === undefined ? 'idle' : account.apiKeys.status(keyProvider);
  // Connect owns the pasted-key enrollment in one action.
  const rowControls = screen.controls.filter((control) => control !== 'continue' && control !== 'verify-key');

  return <form className="providerAccounts__form" aria-label="Add account" onSubmit={(event) => {
    event.preventDefault();
    if (account.canConnect) void account.connect().then((connected) => { if (connected) onDone(); });
  }}>
    <div className="providerAccounts__field">
      <label htmlFor={`${id}-route`}>Provider</label>
      <select id={`${id}-route`} value={account.route.id} disabled={account.connecting || setup.busy || panelOpen}
        onChange={(event) => account.setRoute(event.target.value as ProviderRouteId)}>
        {PROVIDER_ROUTE_CHOICES.map((item) => <option key={item.id} value={item.id}>{item.label}</option>)}
      </select>
    </div>

    {account.ollamaEndpointOffered && <div className="providerAccounts__field">
      <label htmlFor={`${id}-endpoint`}>Endpoint (optional)</label>
      <p className="providerAccounts__keyGuidance" title="Leave empty to use the Ollama found on this machine. For another installation on this computer, enter its address, for example http://127.0.0.1:11435.">Leave empty for the Ollama on this computer.</p>
      <input id={`${id}-endpoint`} type="url" inputMode="url" autoComplete="off" spellCheck={false} placeholder="http://127.0.0.1:11434"
        disabled={account.connecting} value={account.ollamaEndpoint} onChange={(event) => account.setOllamaEndpoint(event.target.value)} />
    </div>}
    {account.connecting && account.route.id === 'openai-chatgpt' ? <SignInWaitRow />
      : <OnboardingStateRow state={screen.state} line={screen.line} cause={screen.cause} />}
    {screen.source?.kind === 'claude-signin-file' && <p className="providerAccounts__keyGuidance">{claudeSessionOwnership}</p>}
    {account.route.id === 'openai-chatgpt' && <p className="providerAccounts__keyGuidance">Gormlin will open your external browser for authorization. Your ChatGPT plan is used only if the account grants plan access.</p>}
    {account.ollamaLine && <p className="providerAccounts__keyGuidance">{account.ollamaLine}</p>}
    {account.keyChoiceOffered && <KeySourceChoice value={account.keyChoice} onChange={account.setKeyChoice}
      disabled={account.connecting} className="providerAccounts__keyChoice" />}
    {account.route.id === 'openai-codex' && screen.source && <p>{account.codexSignInLine}</p>}
    {account.route.id === 'openai-codex' && screen.source?.endpoint && <dl className="providerAccounts__sourcePaths">
      <div><dt>Resolved executable</dt><dd><code>{screen.source.endpoint}</code></dd></div>
      {screen.source.installation_path && <div><dt>Installation locator</dt><dd><code>{screen.source.installation_path}</code></dd></div>}
    </dl>}
    {screen.link !== undefined && <p className="setup__link">
      <a href={screen.link.url} target="_blank" rel="noreferrer">{screen.link.label}</a>
    </p>}

    {account.codexInstall.panelOpen && <CodexInstallPanel installer={account.codexInstall} />}

    {setup.panel === 'install' && <ClaudeCodeConsentPanel title={PANEL_TITLE} commandLine={setup.commandLine}
      state={setup.progress?.state} line={setup.progress?.line}
      cause={setup.progress?.cause} busy={setup.busy} runLabel={RUN_LABEL}
      onRun={() => void account.runSetupCommand()} onCancel={setup.close} />}

    {!panelOpen && setup.progress !== null && <OnboardingStateRow state={setup.progress.state}
      line={setup.progress.line} cause={setup.progress.cause} />}

    {!panelOpen && (rowControls.length > 0 || account.filePickError !== null) && <div className="providerAccounts__actions">
      {screen.controls.includes('install') && <button type="button" className="providerAccounts__primary"
        disabled={account.connecting || setup.busy} onClick={account.route.id === 'openai-codex' ? account.codexInstall.open : setup.openInstall}>Install {account.route.id === 'openai-codex' ? 'Codex' : 'Claude Code'}</button>}
      {screen.controls.includes('sign-in') && <button type="button" className="providerAccounts__primary"
        disabled={account.connecting || setup.busy} onClick={() => void setup.launchSignIn()}>Sign in</button>}
      {screen.controls.includes('choose-file') && <button type="button"
        disabled={account.connecting || account.filePickPending}
        onClick={account.pickFile}>{account.filePickPending ? 'Choosing…' : 'Choose a different file'}</button>}
      {screen.controls.includes('check-again') && <button type="button"
        disabled={account.connecting || account.discoveryReading || setup.busy}
        onClick={() => void account.recheck()}>Check again</button>}
      {account.filePickError !== null && <span className="providerAccounts__cause">
        <StatusIndicator state={stateFor('failed')} showWord={false} />{account.filePickError}</span>}
    </div>}

    {screen.pasteKey && keyProvider !== undefined && guidance !== undefined && <div className="providerAccounts__field">
      <label htmlFor={`${id}-key`}>{account.route.label} key</label>
      <p className="providerAccounts__keyGuidance">Get a key from {guidance.where}
        {guidance.url !== undefined && <> <a href={guidance.url} target="_blank" rel="noreferrer">Open key page</a></>}</p>
      <p className="providerAccounts__keyGuidance">Looks like <code>{guidance.looksLike}</code></p>
      <input id={`${id}-key`} type="password" autoComplete="off" spellCheck={false} placeholder={guidance.placeholder}
        disabled={account.connecting || keyStatus === 'connecting'}
        value={account.apiKeys.value(keyProvider)} onChange={(event) => account.apiKeys.setValue(keyProvider, event.target.value)} />
      <span role="status">{keyStatus !== 'idle' && <StatusIndicator state={stateFor(keyStatus === 'connected' ? 'healthy'
        : keyStatus === 'failed' ? 'failed' : keyStatus === 'connecting' ? 'loading' : 'interrupted')} />}</span>
    </div>}

    {account.connectHold && <p className="providerAccounts__cause" role="status">
      <StatusIndicator state={stateFor('holding')} showWord={false} />{account.connectHold}
    </p>}

    {account.connectError && <p className="providerAccounts__cause" role="alert">
      <StatusIndicator state={account.connectErrorState ?? stateFor('failed')} showWord={false} />{account.connectError}</p>}

    <div className="providerAccounts__actions">
      <button type="submit" className="providerAccounts__primary" disabled={!account.canConnect}>{account.connecting ? 'Connecting…' : account.route.id === 'openai-chatgpt' ? 'Continue with ChatGPT' : 'Connect'}</button>
      <button type="button" disabled={account.cancelPending}
        onClick={account.connecting ? () => void account.cancelConnect() : onDone}>{account.cancelPending ? 'Requesting cancellation…' : 'Cancel'}</button>
    </div>
  </form>;
}
