import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { acrossEveryDrop } from '../bridge/acrossDrops';
import type { RouteModelChoice } from '../bridge/routeModelChoiceClient';
import type { LocalModelOperation } from '../bridge/generated/onboardingLocal.gen';
import { useOllamaModelPull, pullFinished } from '../admin/useOllamaModelPull';
import { createUIEventReporter } from '../diagnostic/uiEvent';
import { setupCause } from './setupDiagnostics';

/** The route types that run models on this computer's Ollama, whose listing is what is on disk. */
const LOCAL_OLLAMA_ROUTES = new Set(['RT-OLLAMA-LOCAL-PROXY', 'ollama.local.proxy']);

export type StartingModelPresence = 'present' | 'absent' | 'unobserved' | 'not_local';
export interface StartingModelController {
  readonly presence: StartingModelPresence;
  readonly model: string;
  /** Set once a pull finished and the route still did not list the model. */
  readonly pulledButUnlisted: boolean;
  readonly pull: { readonly operation: LocalModelOperation | null; readonly error: string | null; readonly running: boolean;
    readonly start: () => void; readonly check: () => void };
}

/** A setup save has landed (or failed and says so): it no longer moves the settings revision. */
export const saveSettled = (save: { readonly persisting: boolean; readonly error: string }): boolean => !save.persisting || save.error !== '';

/** The host's cause when a listing read the settings revision while a save was moving it. */
const REVISION_STALE = 'revision_stale';

/**
 * Review's check that the primary agent's starting model is on disk. The starting model's own route is listed
 * again when Review opens: for a local Ollama route that listing is exactly the models on disk, so a model it
 * does not list is not there. "Pull now" is the existing local pull (the one Admin › Providers runs), which
 * downloads onto the Ollama under General › Embedding ollama URL; the route is listed again when it finishes.
 *
 * The caller makes active true only once the setup saves have landed (saveSettled): every save moves the settings
 * revision, and the host refuses a listing that read the revision while it moved. The host reads the revision itself
 * on each request, so a listing that still meets a moving revision is asked once more, and only then reported.
 */
export function useStartingModelPresence(client: HostClient, active: boolean, choice: RouteModelChoice | null | undefined): StartingModelController {
  const [presence, setPresence] = useState<StartingModelPresence>('unobserved');
  const [pulledButUnlisted, setPulledButUnlisted] = useState(false);
  const epoch = useRef(0);
  const pulled = useRef(false);
  const local = Boolean(choice && LOCAL_OLLAMA_ROUTES.has(choice.route_type_id));
  const read = useCallback(async () => {
    const mine = ++epoch.current;
    const report = createUIEventReporter((event) => client.uiEvent(event));
    try {
      if (!choice || !local) { setPresence('not_local'); return; }
      const list = () => acrossEveryDrop(() => client.listSourceModels({ command_id: crypto.randomUUID(), account_id: choice.account_id,
        route_instance_id: choice.route_instance_id, force: true }));
      let reply = await list();
      if (mine !== epoch.current) return;
      const retried = !reply.inventory_observed && reply.cause_detail === REVISION_STALE;
      if (retried) {
        report.report({ level: 'info', event: 'onboarding.starting_model_presence_retry', surface: 'onboarding', cause: REVISION_STALE,
          fields: { model: choice.vendor_model_id, route: choice.route_instance_id, stale_revision: reply.config_revision ?? null } });
        reply = await list();
        if (mine !== epoch.current) return;
      }
      const next: StartingModelPresence = !reply.inventory_observed ? 'unobserved'
        : reply.models.some((row) => row.id === choice.vendor_model_id) ? 'present' : 'absent';
      setPresence(next); setPulledButUnlisted(next === 'absent' && pulled.current);
      report.report({ level: next === 'present' ? 'debug' : next === 'unobserved' ? 'warn' : 'info', event: 'onboarding.starting_model_presence', surface: 'onboarding',
        ...(reply.cause_type ? { cause: reply.cause_detail ? `${reply.cause_type}:${reply.cause_detail}` : reply.cause_type } : {}),
        fields: { presence: next, model: choice.vendor_model_id, route: choice.route_instance_id, listed_models: reply.models.length,
          after_pull: pulled.current, retried, config_revision: reply.config_revision ?? null } });
    } catch (cause) {
      if (mine !== epoch.current) return;
      setPresence('unobserved');
      report.report({ level: 'warn', event: 'onboarding.starting_model_presence_failed', surface: 'onboarding', cause: setupCause(cause),
        fields: { model: choice?.vendor_model_id ?? null, route: choice?.route_instance_id ?? null, effect: 'no review row' } });
    } finally { report.dispose(); }
  }, [client, choice?.account_id, choice?.route_instance_id, choice?.vendor_model_id, local]);
  useEffect(() => { if (active) void read(); else epoch.current += 1; }, [active, read]);
  const pull = useOllamaModelPull(client, () => { pulled.current = true; void read(); });
  const running = pull.tracking || (pull.operation !== null && !pullFinished(pull.operation));
  return { presence, model: choice?.vendor_model_id ?? '', pulledButUnlisted,
    pull: { operation: pull.operation, error: pull.error, running,
      start: () => { if (choice && !running && !pull.starting) void pull.start(choice.vendor_model_id); }, check: pull.check } };
}
