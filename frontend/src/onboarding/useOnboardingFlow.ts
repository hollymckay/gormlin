import { subscribePushedRead } from '../bridge/stateTopic';
import { useEffect, useRef, useState } from 'react';
import type { HostClient, HostReady } from '../bridge/client';
import type { ProviderTopology, ProviderTopologyRoute } from '../bridge/generated/providers.gen';
import { useKeptTopology, type ProviderTopologyObservation } from '../admin/providerTopologyObservation';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import { useAddAccount } from '../admin/useAddAccount';
import { useCompatConnect } from '../admin/useCompatConnect';
import type { CompatHostKind } from '../bridge/compatConnect';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { onboardingModelSelection, onboardingProviderRoute, onboardingService, desiredDefaultPresent, connectedRoute, existingAccountFor, type OnboardingService } from './onboardingSelection';
import { setupCause } from './setupDiagnostics';
import { causeWords } from './onboardingCauseWords';
import { useRouteModels } from './useRouteModels';
import type { ModelDefaultController } from './useModelDefaultPreference';

export type OnboardingStep = 'provider' | 'model' | 'ollama' | 'accessibility' | 'done';
interface Connected { readonly accountId: string; readonly routeInstanceId: string }
export function useOnboardingFlow(client: HostClient, topology: ProviderTopologyObservation, ready: HostReady | null | undefined,
  modelDefault: ModelDefaultController, firstRun: { readonly inProgress: boolean; readonly unmarked: boolean }) {
  const [step, setStep] = useState<OnboardingStep>('provider');
  const [connected, setConnected] = useState<Connected | null>(null);
  const [ownTopology, setOwnTopology] = useState<ProviderTopology | null>(null);
  const [reuse, setReuse] = useState(false);
  const [modelId, setModelId] = useState('');
  const [mode, setMode] = useState<RouteModelChoice['execution_mode']>('ordinary');
  const [compatKind, setCompatKind] = useState<CompatHostKind | null>(null);
  // Services whose existing account the person turned down ("Set up a different account").
  const [declined, setDeclined] = useState<ReadonlySet<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const initialized = useRef(false);
  const defaultApplied = useRef(false);
  const alive = useRef(true);
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  const view = ownTopology ?? topology.view;
  const revision = view?.config_revision ?? Number(ready?.config_revision ?? 0);
  const account = useAddAccount(client, Boolean(ready), revision,
    view?.accounts.map((row) => row.label) ?? [], topology.refresh, true, view ?? null);
  // The OpenAI-compatible hosts connect through the Admin form's own controller; the step name rides on its receipts.
  const compat = useCompatConnect(client, topology.refresh, 'provider');
  const service: OnboardingService = compatKind ? `compat:${compatKind}` : account.route.id;
  // The account used last in this setup comes first, then the saved default's.
  const lastUsed = useRef<string>(); if (connected) lastUsed.current = connected.routeInstanceId;
  const saved = modelDefault.current?.route_model;
  const preferred = [lastUsed.current, saved?.route_instance_id] as const;
  const route = view?.routes.find((row) => row.account_id === connected?.accountId && row.route_instance_id === connected?.routeInstanceId);
  const models = useRouteModels(client, step === 'model' && connected ? { ...connected, revision: view?.config_revision } : null);
  useEffect(() => {
    alive.current = true; reporter.current = createUIEventReporter((event) => client.uiEvent(event));
    return () => { alive.current = false; reporter.current?.dispose(); reporter.current = undefined; };
  }, [client]);
  useEffect(() => {
    reporter.current?.report({ level: 'info', event: 'onboarding.step', surface: 'onboarding', fields: { step, route: compatKind || account.chosen ? service : null } });
  }, [step, service, account.chosen, compatKind]);
  /** Goes on with an account that is there: its service is the one picked, with the saved model when it is the saved default's. */
  const takeAccount = (there: ProviderTopologyRoute) => {
    const id = onboardingProviderRoute(there.route_type_id), kept = saved?.route_instance_id === there.route_instance_id ? saved : undefined;
    if (id) { setCompatKind(null); account.setRoute(id); } else if (there.compat) setCompatKind(there.compat.host_kind);
    setConnected({ accountId: there.account_id, routeInstanceId: there.route_instance_id }); setReuse(true);
    defaultApplied.current = kept !== undefined; setModelId(kept?.vendor_model_id ?? ''); setMode(kept?.execution_mode ?? there.execution_modes[0] ?? 'ordinary');
  };
  useEffect(() => {
    // The add-account session starts over when the host becomes ready, which would drop a choice made before that.
    if (initialized.current || !modelDefault.loaded || !view || !ready) return;
    initialized.current = true;
    const kept = saved && desiredDefaultPresent(saved, view) ? saved : undefined;
    // First run goes on after a restart: what it had connected is the choice, with or without a saved model.
    const going = firstRun.inProgress ? connectedRoute(view, kept?.route_instance_id) : undefined;
    const chosen = kept ? view.routes.find((row) => row.route_instance_id === kept.route_instance_id) : going;
    if (!chosen || !onboardingService(chosen)) return;
    takeAccount(chosen);
    if (going) reporter.current?.report({ level: 'info', event: 'onboarding.first_run_resumed', surface: 'onboarding',
      fields: { account_id: chosen.account_id, route_instance_id: chosen.route_instance_id, saved_model: kept !== undefined } });
  }, [account, firstRun.inProgress, modelDefault.current, modelDefault.loaded, ready, view]);
  // A healthy account the graph already holds for the chosen service is the selection: Continue goes on to the
  // model step instead of the duplicate-sign-in dead end (project lead, 2026-11-05 20:48). It waits for the saved default.
  const existing = (compatKind || account.chosen) && view && !declined.has(service) ? existingAccountFor(view, service, ...preferred) : undefined;
  useEffect(() => {
    if (busy || !modelDefault.loaded || !initialized.current || defaultApplied.current || connected || !existing) return;
    setConnected({ accountId: existing.accountId, routeInstanceId: existing.routeInstanceId });
    setMode(existing.mode); setReuse(true);
    reporter.current?.report({ level: 'info', event: 'onboarding.existing_account_offered', surface: 'onboarding',
      fields: { route: service, account_id: existing.accountId, route_instance_id: existing.routeInstanceId, healthy_accounts: existing.count } });
  }, [busy, service, connected, existing?.accountId, existing?.routeInstanceId, modelDefault.loaded]);
  // A model the person (or the saved default) chose stays chosen, too small or not. Otherwise the step preselects the
  // host-backed preferred model, and nothing when every listed model is too small: Continue then waits for a choice.
  useEffect(() => {
    if (models.observed && models.choices.length === 0) { setModelId(''); return; }
    if (!models.choices.length || models.choices.some((row) => row.id === modelId)) return;
    setModelId(models.preferred);
    const position = models.choices.findIndex((row) => row.id === models.preferred);
    reporter.current?.report({ level: 'info', event: 'onboarding.model_preselected', surface: 'onboarding',
      fields: { model: models.preferred || null, passed_over: position < 0 ? models.choices.length : position, listed: models.choices.length } });
  }, [models.choices, models.observed, models.preferred, modelId]);
  const failure = (value: unknown) => {
    const cause = setupCause(value); setError(`Setup could not confirm this step: ${causeWords(cause)}. You can still skip setup.`);
    reporter.current?.report({ level: 'warn', event: 'onboarding.step_failed', surface: 'onboarding', cause, fields: { step, route: service } });
  };
  const connectChosen = async (): Promise<Connected | null> => {
    if (!compatKind) return account.connect();
    const reply = await compat.connect();
    return reply ? { accountId: reply.account_id, routeInstanceId: reply.route_instance_id } : null;
  };
  const resetChoice = () => { initialized.current = true; defaultApplied.current = false; setReuse(false); setConnected(null); setOwnTopology(null); setError(''); };
  // Another service picked in the list does not disconnect the account that is there: Continue goes on with it until
  // something is typed or found for the picked one, and connects that then.
  const kept = useKeptTopology(topology).view;
  const there = kept ? connectedRoute(kept, ...preferred) : undefined;
  const canConnect = compatKind ? compat.canConnect : account.canConnect;
  const started = compatKind ? compat.typed || compat.connecting
    : account.connecting || account.cancelPending || account.setup.panel !== 'none' || account.codexInstall.panelOpen;
  const goesOn = !connected && !canConnect && !started && modelDefault.loaded ? there : undefined;
  const continueProvider = async () => {
    if (busy) return; initialized.current = true; setError('');
    if (goesOn) { takeAccount(goesOn); setStep('model'); return; }
    if (reuse && connected) { setStep('model'); return; }
    setBusy(true);
    try {
      const result = connected ?? await connectChosen(); if (!result || !alive.current) return;
      setConnected(result);
      const observed = await topology.refresh(); if (!alive.current) return;
      const exact = observed.routes.find((row) => row.account_id === result.accountId && row.route_instance_id === result.routeInstanceId);
      if (!exact || !exact.enabled) throw { code: 'enrolled_route_not_observed' };
      setOwnTopology((old) => old && old.config_revision > observed.config_revision ? old : observed); setConnected(result); setMode(exact.execution_modes[0] ?? 'ordinary'); setModelId(''); setReuse(true); setStep('model');
    } catch (cause) { if (alive.current) failure(cause); }
    finally { if (alive.current) setBusy(false); }
  };
  const continueModel = () => {
    setError('');
    try {
      if (!models.inventory || !route || models.inventory.config_revision !== view?.config_revision) throw { code: 'onboarding_route_identity_unobserved' };
      modelDefault.choose(onboardingModelSelection(models.inventory, route, modelId, mode)); setStep('ollama');
    } catch (cause) { failure(cause); }
  };
  const [topologyRetry, setTopologyRetry] = useState(0);
  useEffect(() => {
    if (!connected || step !== 'provider' && models.inventory?.config_revision === view?.config_revision) return;
    let active = true;
    const observe = async () => {
      try {
        const observed = await topology.refresh(); if (!active) return;
        const exact = observed.routes.find((row) => row.account_id === connected.accountId && row.route_instance_id === connected.routeInstanceId);
        if (!exact) throw { code: 'enrolled_route_not_observed' };
        setOwnTopology((old) => old && old.config_revision > observed.config_revision ? old : observed);
        if (step === 'provider' && !reuse) { setReuse(true); setMode(exact.execution_modes[0] ?? 'ordinary'); setStep('model'); setError(''); }
      } catch (cause) { if (active) failure(cause); }
    };
    // A connection that committed but whose topology read failed is observed,
    // never enrolled again. A catalog revision change refreshes its exact route.
    // A failed read is observed again when the host applies a new configuration revision (the topology changes with it),
    // not on a timer.
    const stop = !reuse || step === 'model' && models.inventory && models.inventory.config_revision !== view?.config_revision
      ? subscribePushedRead(client, 'config', observe) : undefined;
    return () => { active = false; stop?.(); };
  }, [connected?.accountId, connected?.routeInstanceId, models.inventory?.config_revision, reuse, step, topology.refresh, view?.config_revision, topologyRetry]);
  const finishOllama = (answer: string) => {
    reporter.current?.report({ level: 'info', event: 'onboarding.memory_question', surface: 'onboarding', fields: { answer } }); setStep('accessibility');
  };
  const chosenAccount = connected && reuse ? view?.accounts.find((row) => row.account_id === connected.accountId)?.label : undefined;
  const declineExisting = () => { setDeclined((old) => new Set(old).add(service)); resetChoice(); if (compatKind) compat.choosePreset(compatKind); };
  return { step, busy, error, retry: () => { setError(''); setTopologyRetry((value) => value + 1); }, connected, route, models, modelId, setModelId, mode, setMode, chosenAccount,
    declineExisting, existingAccounts: existing?.count ?? 0,
    account: { ...account, setRoute: (id: Parameters<typeof account.setRoute>[0]) => { resetChoice(); setCompatKind(null); account.setRoute(id); } },
    compat: { controller: compat, kind: compatKind, choose: (kind: CompatHostKind) => { resetChoice(); setCompatKind(kind); compat.choosePreset(kind); } },
    anyConnected: there !== undefined || connected !== null && !reuse, // the second: connected a moment ago and not read yet
    goesOnWith: goesOn && (kept?.accounts.find((row) => row.account_id === goesOn.account_id)?.label ?? goesOn.account_id),
    canConnectProvider: !firstRun.unmarked && !connected && canConnect,
    canContinueProvider: !firstRun.unmarked && (connected !== null || canConnect || goesOn !== undefined),
    continueProvider, continueModel, finishOllama, answerAccessibility: () => setStep('done'),
    back: () => { setError(''); setStep('provider'); }, toModel: () => { setError(''); setStep('model'); } };
}
