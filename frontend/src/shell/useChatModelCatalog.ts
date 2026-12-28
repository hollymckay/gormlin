import { useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react';
import type { HostClient, HostReady } from '../bridge/client';
import { chatBindingsFromTopology } from '../bridge/providerCatalog';
import type { ProviderTopology } from '../bridge/generated/providers.gen';
import type { RecoverableProviderTopologyObservation } from '../admin/providerTopologyObservation';
import { adminErrorText } from '../admin/adminErrorText';
import type { RecoveryContext } from '../bridge/reconnectController';
import { acrossDrops } from '../bridge/acrossDrops';
import { createPushedReadController, ReadInvalidated, type PushedReadController, type ReadGuard } from '../bridge/stateTopic';
import { subscribeProviderModelInvalidation } from '../bridge/providerModelInvalidationEvents';

const identity = (ready: Pick<HostReady, 'endpoint'> | null) => ready === null ? null
  : JSON.stringify(ready.endpoint ?? 'native-host');

export function useChatModelCatalog(client: HostClient, ready: HostReady | null, setReady: Dispatch<SetStateAction<HostReady | null>>) {
  const [busy, setBusy] = useState(false), [error, setError] = useState<string | null>(null);
  const [revision, setRevision] = useState<number | null>(null);
  const [view, setView] = useState<ProviderTopology | null>(null);
  const [topologyBusy, setTopologyBusy] = useState(false), [topologyError, setTopologyError] = useState<string | null>(null);
  const [stale, setStale] = useState(false), [observedAt, setObservedAt] = useState<string | null>(null);
  const inputs = useRef({ client, ready }); inputs.current = { client, ready };
  const owner = useRef<PushedReadController | null>(null);
  const lifetime = useRef(0), context = useRef<RecoveryContext>();
  const latest = useRef<{ topology: ProviderTopology; guard: ReadGuard }>();
  const projectBindings = useRef(false);
  const source = identity(ready);

  const invalidate = useCallback(() => {
    ++lifetime.current;
    context.current = undefined;
    owner.current?.invalidate();
    latest.current = undefined;
    setStale(true);
    setTopologyBusy(false); setBusy(false); setTopologyError(null); setError(null);
  }, []);

  useEffect(() => {
    const ticket = ++lifetime.current;
    const active = () => inputs.current.client === client && lifetime.current >= ticket;
    const queue = createPushedReadController(client, 'config', async guard => {
      const admission = lifetime.current, admittedSource = identity(inputs.current.ready);
      const authority = guard.recovery;
      const current = () => active() && lifetime.current === admission && guard.isCurrent()
        && (authority ? !authority.signal.aborted && authority.isCurrent()
          && (inputs.current.ready === null || admittedSource === null || identity(inputs.current.ready) === admittedSource)
          : admittedSource !== null && identity(inputs.current.ready) === admittedSource);
      const check = () => { if (!current()) throw new ReadInvalidated(); };
      check();
      setTopologyBusy(previous => current() ? true : previous);
      setTopologyError(previous => current() ? null : previous);
      try {
        const next = await client.readProviderTopology();
        check();
        const expected = inputs.current.ready?.config_revision;
        if (expected !== undefined && next.config_revision < Number(expected))
          throw new Error('Provider topology is older than the current host configuration.');
        latest.current = { topology: next, guard: { ...guard, isCurrent: current, check } };
        setView(previous => current() ? next : previous);
        setStale(previous => current() ? false : previous);
        const time = new Date().toISOString();
        setObservedAt(previous => current() ? time : previous);
        if (projectBindings.current) {
          const bindings = next.runtime_state === 'active' && next.runtime_revision === next.config_revision
            ? chatBindingsFromTopology(next) : [];
          setReady(previous => {
            if (!current() || previous === null || identity(previous) !== admittedSource) return previous;
            const remaining = new Map(bindings.map(binding => [binding.model_binding_id, binding]));
            const ordered = previous.bindings.flatMap(binding => {
              const replacement = remaining.get(binding.model_binding_id);
              if (!replacement) return [];
              remaining.delete(binding.model_binding_id);
              return [replacement];
            });
            return { ...previous, bindings: [...ordered, ...remaining.values()], config_revision: next.config_revision };
          });
          setRevision(previous => current() ? next.config_revision : previous);
        }
      } catch (cause) {
        if (current()) {
          setTopologyError(previous => current() ? adminErrorText(cause, 'Provider topology could not be read.') : previous);
          setStale(previous => current() ? true : previous);
          void client.uiEvent({ level: 'warn', event: 'provider.topology.read_failed', surface: 'shell',
            fields: { reader: 'provider-topology', epoch: authority?.epoch ?? 'native', cause: 'required-read-failed' } }).catch(() => undefined);
        }
        throw cause;
      } finally { setTopologyBusy(previous => current() ? false : previous); }
    }, { initialRead: false, isCurrent: active });
    owner.current = queue;
    // The controller re-reads on its own host-ready signal, but this listener
    // runs after it and its invalidate() discards that read; read again here
    // (the controller's own invalidate-then-read pattern), or the topology view
    // stays empty and the composer never lists a model.
    const stopReady = client.subscribeHostReady(() => { invalidate(); void queue.refresh().catch(() => undefined); });
    return () => {
      stopReady(); queue.dispose();
      if (owner.current === queue) { owner.current = null; context.current = undefined; }
      ++lifetime.current;
    };
  }, [client, invalidate, setReady]);

  // Presentation readiness can disappear during recovery; the exact context is
  // independently authoritative and must not be replaced by lastReady().
  useEffect(() => {
    if (!context.current) {
      invalidate();
      if (source !== null) void owner.current?.refresh().catch(() => undefined);
    }
  }, [client, source, invalidate]);

  const drain = useCallback(async (recovery?: RecoveryContext) => {
    const queue = owner.current;
    if (!queue || inputs.current.client !== client) throw new ReadInvalidated();
    if (recovery) {
      if (recovery.signal.aborted || !recovery.isCurrent()) throw new ReadInvalidated();
      if (context.current !== recovery) { invalidate(); context.current = recovery; }
    }
    const admission = lifetime.current;
    // R0 owns drain authority; this reference only lets source effects recognize
    // an active recovery. Releasing it never changes an admitted guard.
    const joined = context.current;
    try {
      await queue.refresh(recovery);
      const result = latest.current;
      if (admission !== lifetime.current || !result) throw new ReadInvalidated();
      result.guard.check();
      return result.topology;
    } finally {
      if (context.current === joined) context.current = undefined;
    }
  }, [client, invalidate]);

  const refreshChatModels = useCallback(async () => {
    const admission = lifetime.current;
    projectBindings.current = true;
    const authority = context.current, admittedSource = identity(inputs.current.ready);
    const current = () => lifetime.current === admission && inputs.current.client === client
      && (authority ? !authority.signal.aborted && authority.isCurrent()
        : admittedSource !== null && identity(inputs.current.ready) === admittedSource);
    setBusy(previous => current() ? true : previous);
    setError(previous => current() ? null : previous);
    try { return await drain(); }
    catch (cause) {
      setError(previous => current() ? adminErrorText(cause, 'Chat models could not be verified. The earlier catalog is retained.') : previous);
      throw cause;
    } finally { setBusy(previous => current() ? false : previous); }
  }, [client, drain]);
  useEffect(() => subscribeProviderModelInvalidation(() => {
    void refreshChatModels().catch(() => undefined);
  }), [refreshChatModels]);

  const recover = useCallback((recovery: RecoveryContext) => drain(recovery), [drain]);
  // A read that a new connection cut off is asked again for that one: once per replacement, never for a failed read.
  const refresh = useCallback(async () => {
    for (;;) {
      const admission = lifetime.current, asked = identity(inputs.current.ready);
      try { return await acrossDrops(() => drain()); }
      catch (cause) {
        if (!(cause instanceof ReadInvalidated) || lifetime.current === admission && identity(inputs.current.ready) === asked) throw cause;
      }
    }
  }, [drain]);
  const current = source !== null || (!!context.current && context.current.isCurrent() && !context.current.signal.aborted);
  const observationCurrent = current && !!latest.current?.guard.isCurrent();
  const providerTopology: RecoverableProviderTopologyObservation = {
    view: observationCurrent ? view : null, busy: current && topologyBusy, error: current ? topologyError : null,
    stale: stale || !current, observedAt: observationCurrent ? observedAt : null, refresh, recover, invalidate,
  };
  return { refreshChatModels, chatModelsBusy: busy, chatModelsError: error, chatModelsRevision: revision, providerTopology };
}
