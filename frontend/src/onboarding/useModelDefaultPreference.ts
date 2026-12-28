import { useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { ModelDefaultOwner } from './modelDefaultState';
import { subscribeProviderModelInvalidation } from '../bridge/providerModelInvalidationEvents';

export function useModelDefaultPreference(client: HostClient, ready: boolean) {
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  const owner = useMemo(() => new ModelDefaultOwner(client, (event) => reporter.current?.report(event)), [client]);
  const [observed, setObserved] = useState(() => ({ owner, state: owner.snapshot() }));
  useEffect(() => {
    reporter.current = createUIEventReporter((event) => client.uiEvent(event)); owner.start((state) => setObserved({ owner, state }));
    return () => { owner.stop(); reporter.current?.dispose(); reporter.current = undefined; };
  }, [client, owner]);
  useEffect(() => { owner.setReady(ready); }, [owner, ready]);
  useEffect(() => client.subscribeHostReady(() => owner.connected()), [client, owner]);
  useEffect(() => subscribeProviderModelInvalidation(() => owner.read()), [owner]);
  return { ...(observed.owner === owner ? observed.state : owner.snapshot()), choose: (choice: RouteModelChoice) => owner.choose(choice), read: () => owner.read() };
}
export type ModelDefaultController = ReturnType<typeof useModelDefaultPreference>;
