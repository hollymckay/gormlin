import { createContext, useCallback, useContext, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { PaneRecoveryProvider, createPaneRecoveryScope, type PaneRecoveryScope } from './paneRecovery';
import type { HostViewRecovery, RecoveryView } from './useHostConnection';

interface RecoveryOwner {
  views: HostViewRecovery;
  adminScope: PaneRecoveryScope;
  adminRequired: readonly string[];
  setActiveSurface(surface: string): void;
  setAdminSection(section: string): void;
}
const Context = createContext<RecoveryOwner | null>(null);

/** Must wrap Layout itself: shell-owned controller hooks register from inside it. */
export function RemotePaneRecoveryProvider({ readyForEpoch, children }: {
  readyForEpoch: HostViewRecovery['readyForEpoch']; children: ReactNode;
}) {
  const [surface, setSurface] = useState('chat');
  const [section, setSection] = useState('general');
  const [commit, setCommit] = useState(0);
  const waiting = useRef<Array<() => void>>([]);
  const latest = useRef({ surface, section, readyForEpoch });
  latest.current = { surface, section, readyForEpoch };
  const settleMounted = useCallback(() => new Promise<void>(resolve => {
    waiting.current.push(resolve);
    setCommit(value => value + 1);
  }), []);
  useLayoutEffect(() => {
    const pending = waiting.current.splice(0);
    pending.forEach(resolve => resolve());
  }, [commit]);
  const scope = useMemo(() => createPaneRecoveryScope({ pane: 'board', settleMounted }), [settleMounted]);
  const adminScope = useMemo(() => createPaneRecoveryScope({ pane: 'admin', settleMounted }), [settleMounted]);
  const required = surface === 'admin' && section === 'diagnostics' ? ['admin.recent-problems']
    : surface === 'admin' && section === 'general' ? ['admin.general'] : [];
  const rootRequired = surface === 'board' || surface === 'jobs' ? ['control-plane'] : [];
  // The Admin scope outlives its panels. Clear its selection when the surface leaves
  // Admin: on return the new reader registers while this provider still renders the
  // previous surface, and that stale select([]) would invalidate the read it just began.
  useLayoutEffect(() => {
    if (surface !== 'admin') adminScope.select([]);
  }, [adminScope, surface]);
  const views = useMemo<HostViewRecovery>(() => {
    const refresh = (pane: RecoveryView): HostViewRecovery['refresh'][RecoveryView] => async (epoch, context) => {
      try {
        await (pane === 'admin' ? adminScope : scope).refresh(epoch, context);
      } catch (error) {
        if (context.signal.aborted || !context.isCurrent() || epoch !== context.epoch) throw error;
        // The individual owner presents its failure. Preserve chat and journal
        // recovery while retaining a diagnostic receipt for this pane.
        console.warn('host.pane.recovery_incomplete', { pane, epoch,
          cause: error instanceof Error ? error.name : 'read-failed' });
      }
    };
    return {
      readyForEpoch: (epoch, context) => latest.current.readyForEpoch(epoch, context),
      mountedViews: () => {
        const current = latest.current.surface;
        return current === 'board' || current === 'jobs' || current === 'admin' ? [current] : [];
      },
      refresh: { board: refresh('board'), jobs: refresh('jobs'), admin: refresh('admin') },
    };
  }, [adminScope, scope]);
  const value = useMemo(() => ({ views, adminScope, adminRequired: required, setActiveSurface: setSurface, setAdminSection: setSection }), [views, adminScope, surface, section]);
  return <Context.Provider value={value}><PaneRecoveryProvider scope={scope} required={rootRequired}>{children}</PaneRecoveryProvider></Context.Provider>;
}

export function useBrowserPaneRecovery(): RecoveryOwner | null { return useContext(Context); }
