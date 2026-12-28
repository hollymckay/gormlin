/**
 * The machine-fact read behind question 1.
 *
 * The app finds out what this machine has; the person is never asked. Each read is
 * a fresh bounded observation with no durable state, so "Check again" is just
 * another read and a stale reply is authority for nothing: a read that fails
 * replaces the rows with a refusal word rather than leaving the old ones on screen
 * looking current.
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossEveryDrop } from '../bridge/acrossDrops';
import type { DiscoveredCredentialSource } from '../bridge/generated/providers.gen';
import { causeTypeOf, refusalPresentation } from '../bridge/refusalCause';

export interface RouteDiscovery {
  readonly sources: readonly DiscoveredCredentialSource[] | null;
  readonly observedAt: string | null;
  readonly reading: boolean;
  /** The refusal's own word when the read itself failed. It asserts nothing about the machine. */
  readonly failure: string | null;
  readonly recheck: () => Promise<void>;
}

/** One short word for a failed read, from the host's closed cause vocabulary where it sent one. */
export function discoveryFailureWord(reason: unknown): string {
  const classified = refusalPresentation(causeTypeOf(reason));
  if (classified) return classified.word;
  const code = reason && typeof reason === 'object' && 'code' in reason && typeof reason.code === 'string' ? reason.code : '';
  return code === 'no-host' ? 'Host unavailable' : code || 'Not observed';
}

export function useRouteDiscovery(client: HostClient, active: boolean): RouteDiscovery {
  const [sources, setSources] = useState<readonly DiscoveredCredentialSource[] | null>(null);
  const [observedAt, setObservedAt] = useState<string | null>(null);
  const [reading, setReading] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  // A read in flight when the session closes or reopens is stale.
  const epoch = useRef(0);

  const read = useCallback(async () => {
    const version = ++epoch.current;
    const current = () => epoch.current === version;
    setReading(true);
    try {
      const reply = await acrossEveryDrop(() => client.readCredentialDiscovery());
      if (!current()) return;
      setSources(reply.sources); setObservedAt(reply.observed_at); setFailure(null);
    } catch (reason) {
      if (!current()) return;
      // The previous rows are dropped: they described a different moment.
      setSources(null); setObservedAt(null); setFailure(discoveryFailureWord(reason));
    } finally { if (current()) setReading(false); }
  }, [client]);

  useEffect(() => {
    epoch.current += 1; setSources(null); setObservedAt(null); setFailure(null); setReading(false);
    if (active) void read();
  }, [active, read]);

  return { sources, observedAt, reading, failure, recheck: read };
}
