import { useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { createPushedReadController } from '../bridge/stateTopic';
import type { PageAccessibilityPolicy } from '../bridge/configClient';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { PageAccessibilityOwner } from './pageAccessibilityState';

export function usePageAccessibilityPreference(client: HostClient, ready: boolean) {
  const reporter = useRef<ReturnType<typeof createUIEventReporter>>();
  const owner = useMemo(() => new PageAccessibilityOwner(client, (event) => reporter.current?.report(event)), [client]);
  const [observed, setObserved] = useState(() => ({ owner, state: owner.snapshot() }));
  useEffect(() => {
    reporter.current = createUIEventReporter((event) => client.uiEvent(event)); owner.start((state) => setObserved({ owner, state }));
    return () => { owner.stop(); reporter.current?.dispose(); reporter.current = undefined; };
  }, [client, owner]);
  useEffect(() => { owner.setReady(ready); }, [owner, ready]);
  useEffect(() => client.subscribeHostReady(() => owner.connected()), [client, owner]);
  useEffect(() => createPushedReadController(client, 'config', async () => owner.follow(), { initialRead: false, minGapMs: 1000 }).dispose, [client, owner]);
  return { ...(observed.owner === owner ? observed.state : owner.snapshot()), choose: (choice: Exclude<PageAccessibilityPolicy, ''>) => owner.choose(choice), read: () => owner.read() };
}
export type PageAccessibilityController = ReturnType<typeof usePageAccessibilityPreference>;
