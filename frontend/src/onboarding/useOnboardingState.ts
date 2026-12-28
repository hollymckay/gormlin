import { subscribeStateTopic } from '../bridge/stateTopic';
import { useModelDefaultPreference } from './useModelDefaultPreference';
import { usePageAccessibilityPreference } from './usePageAccessibilityPreference';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { OnboardingStateOwner, type OnboardingChoice } from './onboardingState';

/** Shared config preference and retry intent live with the mounted workspace. */
export function useOnboardingState(client: HostClient, ready: boolean) {
  const modelDefault = useModelDefaultPreference(client, ready);
  const accessibility = usePageAccessibilityPreference(client, ready);
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  const owner = useMemo(() => new OnboardingStateOwner({ client, report: (event) => reporter.current?.report(event) }), [client]);
  const [observed, setObserved] = useState(() => ({ owner, state: owner.snapshot() }));
  useEffect(() => {
    reporter.current = createUIEventReporter((event) => client.uiEvent(event));
    owner.start((state) => setObserved({ owner, state }));
    return () => { owner.stop(); reporter.current?.dispose(); reporter.current = undefined; };
  }, [client, owner]);
  useEffect(() => { owner.setReady(ready); }, [owner, ready]);
  useEffect(() => client.subscribeHostReady(() => owner.connected()), [client, owner]);
  useEffect(() => subscribeStateTopic(client, 'config', () => owner.configChanged()), [client, owner]);
  const state = observed.owner === owner ? observed.state : owner.snapshot();
  return { ...state, accessibility, modelDefault, open: () => { accessibility.read(); modelDefault.read(); owner.open(); }, finish: (choice: OnboardingChoice) => owner.finish(choice), retry: () => owner.retry() };
}
