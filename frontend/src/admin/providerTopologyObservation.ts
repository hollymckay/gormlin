import { useRef } from 'react';
import type { RecoveryContext } from '../bridge/reconnectController';
import type { ProviderTopology } from '../bridge/generated/providers.gen';

/** Shell-owned host topology observation. Refresh does not discover provider models. */
export interface ProviderTopologyObservation {
  readonly view: ProviderTopology | null;
  readonly busy: boolean;
  readonly error: string | null;
  readonly stale: boolean;
  readonly observedAt: string | null;
  readonly refresh: () => Promise<ProviderTopology>;
  readonly recover?: (context: RecoveryContext) => Promise<ProviderTopology>;
  readonly invalidate?: () => void;
}

/** A new connection has no list of accounts until it is read again. What the page shows keeps the last one meanwhile, marked
 * stale, so an opened account, a typed key and what was just said about a sign-in stay where they are. */
export function useKeptTopology(now: ProviderTopologyObservation): ProviderTopologyObservation {
  const last = useRef(now.view);
  if (now.view) last.current = now.view;
  return now.view || !last.current ? now : { ...now, view: last.current, stale: true };
}

/** The shell producer guarantees these members; legacy observation producers remain compatible. */
export interface RecoverableProviderTopologyObservation extends ProviderTopologyObservation {
  readonly recover: (context: RecoveryContext) => Promise<ProviderTopology>;
  readonly invalidate: () => void;
}
