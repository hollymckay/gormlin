import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { CompatHostKind } from '../bridge/compatConnect';
import type { APIKeyConnectReply, ProviderTopology } from '../bridge/generated/providers.gen';
import { apiKeyMetadata } from '../onboarding/apiKeyMetadata';
import { useOnboardingAPIKeys } from '../onboarding/useOnboardingAPIKeys';
import { NoLongerWanted } from '../bridge/acrossDrops';
import { adminErrorText } from './adminErrorText';
import { cancelledLine, enrollmentFailureLine } from './providerAddAccount';
import { hostCauseWords } from './compatHostWords';
import { useCompatPresets } from './useCompatPresets';
import { compatBlock, compatFormFromPreset, compatFormPlace, compatFormProblems, editCompatForm, type CompatFormState, type CompatFormValues } from './compatFormValues';

const PROVIDER = 'openai-compat' as const;

export type { CompatFormValues };
export { compatBlock };

/**
 * One Add-an-OpenAI-compatible-host session, shared by Admin and first run. The key lives only in the shared key
 * hook and is cleared on success. `step` names the first-run step; when set, each attempt reports a receipt line.
 * The price choices follow where the typed URL is (compatFormValues); Connect waits for a price the host accepts.
 */
export function useCompatConnect(client: HostClient, refreshTopology: () => Promise<ProviderTopology | undefined>, step?: string) {
  const apiKeys = useOnboardingAPIKeys(client, step !== undefined);
  const { presets, failure: presetFailure, retry: retryPresets } = useCompatPresets(client);
  const [form, setForm] = useState<CompatFormState>(() => compatFormFromPreset('openrouter', null));
  const values = form.values;
  const touched = useRef(false);
  const [failure, setFailure] = useState<string | null>(null);
  const [success, setSuccess] = useState<APIKeyConnectReply | null>(null);
  const [note, setNote] = useState<string | null>(null);
  const key = apiKeys.value(PROVIDER);
  const status = apiKeys.status(PROVIDER);
  const connecting = status === 'connecting';
  const place = useMemo(() => compatFormPlace(values.kind, values.baseURL, presets), [values.kind, values.baseURL, presets]);
  const problems = useMemo(() => compatFormProblems(values, place), [values, place]);
  const problem = problems.any, formProblem = problems.form;
  // Presets arrive after mount; until the person edits, the form takes the host's values for the kind it shows.
  useEffect(() => { if (presets && !touched.current) setForm((old) => compatFormFromPreset(old.values.kind, presets)); }, [presets]);

  // Any edit starts a new connection intent: the key hook keeps a prior request for retries, so drop it.
  const edited = useCallback((next: CompatFormState) => {
    if (connecting) return;
    touched.current = true;
    const held = key;
    apiKeys.setValue(PROVIDER, ''); apiKeys.setValue(PROVIDER, held);
    setForm(next); setFailure(null); setSuccess(null); setNote(null);
  }, [apiKeys, connecting, key]);
  const choosePreset = useCallback((kind: CompatHostKind) => { if (presets) edited(compatFormFromPreset(kind, presets)); }, [edited, presets]);
  const change = useCallback((patch: Partial<CompatFormValues>) => edited(editCompatForm(form, patch, presets)), [edited, form, presets]);
  const setKey = useCallback((value: string) => { if (!connecting) { apiKeys.setValue(PROVIDER, value); setFailure(null); setNote(null); } }, [apiKeys, connecting]);

  const canConnect = !connecting && presets !== null && key.length > 0 && problem === undefined;
  /** The person has put something into the form. */
  const typed = key.length > 0 || JSON.stringify(values) !== JSON.stringify(compatFormFromPreset(values.kind, presets).values);
  const receipt = useCallback((level: 'info' | 'warn', outcome: string, cause?: string) => {
    if (step === undefined) return;
    void client.uiEvent({ level, event: 'onboarding.compat_connect', surface: 'onboarding', ...(cause ? { cause } : {}),
      fields: { step, host_kind: values.kind, outcome } }).catch(() => undefined);
  }, [client, step, values.kind]);
  const connect = useCallback(async (): Promise<APIKeyConnectReply | null> => {
    if (!canConnect) return null;
    setFailure(null); setSuccess(null); setNote(null);
    const base = apiKeyMetadata(PROVIDER);
    const name = values.displayName.trim();
    receipt('info', 'started');
    try {
      const reply = await apiKeys.connect(PROVIDER, { ...base, account_label: `${name} · API key`, billing_lane_label: `${name} — metered API`,
        route_label: `${name} API`, compat: compatBlock(values) });
      setSuccess(reply);
      receipt('info', 'connected');
      void refreshTopology().catch(() => undefined);
      return reply;
    } catch (cause) {
      if (cause instanceof NoLongerWanted) { setNote(cause.message); receipt('info', 'cancelled'); return null; }
      const text = cause instanceof Error ? cause.message : '';
      const words = text !== '' && hostCauseWords(text) !== text ? `${hostCauseWords(text)}.` : enrollmentFailureLine(cause) || adminErrorText(cause, 'Not confirmed');
      setFailure(words);
      receipt('warn', 'failed', adminErrorText(cause, words)); // with the code, which the person does not need
      return null;
    }
  }, [apiKeys, canConnect, receipt, refreshTopology, values]);
  const cancel = useCallback(async () => {
    const added = apiKeys.request(PROVIDER)?.route_instance_id;
    try { setNote(await cancelledLine(await apiKeys.cancel(PROVIDER), added, refreshTopology)); receipt('info', 'cancel_requested'); }
    catch (cause) { setNote(`Cancellation was not confirmed: ${adminErrorText(cause, 'Not confirmed')}`); }
  }, [apiKeys, receipt, refreshTopology]);
  return { values, place, priceNote: form.priceNote, presets, presetFailure, retryPresets, choosePreset, change, key, setKey,
    problem, formProblem, typed, canConnect, connecting, connect, cancel, failure, success, note, status };
}
export type CompatConnectController = ReturnType<typeof useCompatConnect>;
