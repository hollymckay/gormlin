import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossDrops } from '../bridge/acrossDrops';
import type { ProviderModel } from '../bridge/generated/providers.gen';
import type { SourceModelStartWindow, SourceModelsReply } from '../bridge/generated/providers.gen';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { releaseDateOf } from '../shell/modelLineGroups';
import { setupCause } from './setupDiagnostics';
import { subscribeProviderModelInvalidation } from '../bridge/providerModelInvalidationEvents';

/** tooSmall: the host found that the conversation "Open Gormlin" opens would not fit this model's window. */
export interface RouteModelChoice { readonly id: string; readonly label: string; readonly tooSmall?: boolean }
export interface RouteModels {
  readonly choices: readonly RouteModelChoice[]; readonly listing: boolean; readonly observed: boolean;
  readonly failure: string | null; readonly inventory?: SourceModelsReply; readonly refresh: () => void; readonly stale: boolean;
  /** The model to preselect: the first listed one not too small, '' when every listed model is too small. */
  readonly preferred: string;
}
type RouteModelsState = Omit<RouteModels, 'refresh' | 'stale' | 'preferred'>;
export const modelChoice = (model: ProviderModel, tooSmall = false): RouteModelChoice =>
  ({ id: model.id, label: model.display_name || model.id, ...(tooSmall ? { tooSmall } : {}) });
const releaseTime = (model: ProviderModel): number | undefined => {
  const parsed = Date.parse(releaseDateOf({ releasedAt: model.released_at, createdAt: model.created_at }) ?? '');
  return Number.isFinite(parsed) ? parsed : undefined;
};
/** Chat-capable rows, newest first by the composer's release-date rule. Undated rows (Ollama, Codex) keep the
 * provider's order after any dated rows. A row the host's start-window answer marks too small stays in place:
 * the person can still choose it. A model whose window is unknown is never marked. */
export const modelChoices = (models: readonly ProviderModel[], windows: readonly SourceModelStartWindow[] = []): readonly RouteModelChoice[] => {
  const small = new Set(windows.filter((row) => row.forces_compaction).map((row) => row.vendor_model_id));
  return models.filter((model) => !model.unavailable_reason).sort((a, b) => {
    const x = releaseTime(a), y = releaseTime(b);
    return x === undefined ? (y === undefined ? 0 : 1) : y === undefined ? -1 : y - x;
  }).map((model) => modelChoice(model, small.has(model.id)));
};
/** The preselected model: the first listed one not marked too small, so a fresh profile never opens on a model
 * whose window is smaller than Gormlin's own first request. Nothing when every listed model is too small. */
export const preferredChoice = (choices: readonly RouteModelChoice[]): string => choices.find((row) => !row.tooSmall)?.id ?? '';
/** Every list uses one enrolled account/route. Failed observations heal in place. */
export function useRouteModels(client: HostClient, target: { readonly accountId: string; readonly routeInstanceId: string; readonly revision?: number } | null): RouteModels {
  const [state, setState] = useState<RouteModelsState>({ choices: [], listing: false, observed: false, failure: null });
  const epoch = useRef(0);
  const [refreshSequence, setRefreshSequence] = useState(0);
  const forceNext = useRef(false);
  const refresh = useCallback(() => { forceNext.current = true; setRefreshSequence((old) => old + 1); }, []);
  useEffect(() => {
    const current = ++epoch.current;
    const valid = () => epoch.current === current;
    const report = createUIEventReporter((event) => client.uiEvent(event));
    const force = forceNext.current;
    forceNext.current = false;
    const read = async () => {
      if (!target || !valid()) return;
      setState((old) => ({ ...old, listing: true }));
      try {
        const reply = await acrossDrops(client, () => client.listSourceModels({ command_id: crypto.randomUUID(), account_id: target.accountId,
          route_instance_id: target.routeInstanceId, start_windows: true, ...(force ? { force: true } : {}) }));
        if (!valid()) return;
        const choices = modelChoices(reply.models, reply.start_windows);
        setState({ choices, listing: false, observed: reply.inventory_observed,
          failure: reply.inventory_observed ? null : reply.cause_type ?? 'inventory_not_observed', inventory: reply });
        if (!reply.inventory_observed) {
          report.report({ level: 'warn', event: 'onboarding.models_failed', surface: 'onboarding', cause: reply.cause_type ?? 'inventory_not_observed', fields: { route: target.routeInstanceId } });
        } else reportWindows(report, target.routeInstanceId, choices, reply.start_windows);
      } catch (error) {
        if (!valid()) return;
        const cause = setupCause(error); setState({ choices: [], listing: false, observed: false, failure: cause });
        report.report({ level: 'warn', event: 'onboarding.models_failed', surface: 'onboarding', cause, fields: { route: target.routeInstanceId } });
      }
    };
    if (target) {
      setState({ choices: [], listing: false, observed: false, failure: null });
      void read();
    } else setState({ choices: [], listing: false, observed: false, failure: null });
    return () => { epoch.current += 1; report.dispose(); };
  }, [client, target?.accountId, target?.routeInstanceId, refreshSequence]);
  useEffect(() => {
    if (!target) return;
    return subscribeProviderModelInvalidation((event) => {
      if (event.accountId !== target.accountId) return;
      if (event.cause === 'account_removed') {
        epoch.current += 1;
        setState({ choices: [], listing: false, observed: false, failure: 'account_removed' });
      } else {
        forceNext.current = false;
        setRefreshSequence((old) => old + 1);
      }
    });
  }, [target?.accountId, target?.routeInstanceId]);
  return { ...state, refresh, preferred: preferredChoice(state.choices), stale: Boolean(target && state.inventory && target.revision !== undefined
    && state.inventory.config_revision !== target.revision) };
}

/** What the host's start-window answer did to this list: info when it marked a model, debug otherwise. */
function reportWindows(report: ReturnType<typeof createUIEventReporter>, route: string, choices: readonly RouteModelChoice[],
  windows: readonly SourceModelStartWindow[] | undefined) {
  const tooSmall = choices.filter((row) => row.tooSmall).length;
  report.report({ level: tooSmall > 0 ? 'info' : 'debug', event: 'onboarding.model_windows', surface: 'onboarding',
    fields: { route, models: choices.length, answered: windows !== undefined, too_small: tooSmall,
      unknown: windows?.filter((row) => !row.forces_compaction && row.unknown).length ?? 0,
      start_tokens: windows?.find((row) => !row.unknown)?.start_tokens ?? null, preferred: preferredChoice(choices) || null } });
}
