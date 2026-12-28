import type { HostClient } from '../bridge/client';
import type { ProviderTopology, ProviderTopologyRoute } from '../bridge/generated/providers.gen';
import type { SourceModelsCause, SourceModelsReply } from '../bridge/generated/providers.gen';
import { throwReadFailures, type ReadGuard } from '../bridge/stateTopic';
import type { RouteCoordinate, RouteObservation, SourceModelsReadReply } from '../bridge/generated/providers.gen';
import { modelInventoryCauseText, modelInventoryReuseText } from '../bridge/modelInventoryText';
export interface Inventory {
    readonly reply?: SourceModelsReply;
    /** Original retained authority evidence; never inferred from local listing age. */
    readonly retained?: SourceModelsReadReply;
    readonly retainedStatus?: 'current' | 'stale' | 'unavailable';
    /** Local time of the last successful list call, independent of provider clock. */
    readonly lastListedAt?: number;
    readonly unavailableReason?: string;
    readonly reuseNote?: string;
    readonly retry?: boolean;
}
export const successfulModelRefreshIntervalMs = 60_000;
export const inventoryScope = (view: ProviderTopology) => JSON.stringify({
    // Route identity only: a settings edit that leaves every route, generation and credential
    // unchanged must not read as "Provider routes changed".
    routes: view.routes.map(route => [route.account_id, route.route_instance_id, route.generation, route.credential_reference_id, route.enabled, route.billing_lane_id, route.execution_modes, route.availability, route.unavailable_cause])
});
export const failureText = (error: unknown) => error instanceof Error ? error.message : 'Model listing was not reached.';
/** The host's most specific listing cause; see bridge/modelInventoryText. */
export const causeText = (cause: SourceModelsCause | undefined, detail?: string) => modelInventoryCauseText(cause, detail);
export const routeCause = (route: ProviderTopologyRoute) => route.availability === 'unavailable' ? route.unavailable_message ?? `Provider route is unavailable (${route.unavailable_cause ?? 'cause not observed'}).` : route.availability === 'disabled' || !route.enabled ? 'Account route is disabled.' : undefined;
export function inventoryMatches(reply: SourceModelsReply, route: ProviderTopologyRoute, view: ProviderTopology): boolean {
    const resource = view.resources.find(item => item.route_instance_id === route.route_instance_id
        && item.generation === route.generation && item.active);
    // A listing stays valid across config revisions while its route, generation and credential
    // generation are unchanged; a settings edit no longer makes every list "could not be read".
    return reply.account_id === route.account_id
        && reply.route_instance_id === route.route_instance_id && reply.route_type_id === route.route_type_id
        && reply.route_generation === route.generation && reply.credential_reference_id === route.credential_reference_id
        && Boolean(reply.credential_generation && reply.observation_id)
        && (!resource?.credential_generation || resource.credential_generation === reply.credential_generation);
}
export function pushedInventory(old: Inventory | undefined, reply: SourceModelsReply,
    route: ProviderTopologyRoute, view: ProviderTopology): Inventory {
    const reuseNote = modelInventoryReuseText(reply);
    if (reply.inventory_observed)
        return newerInventory(old, { reply, lastListedAt: Date.now(), reuseNote });
    const retained = old?.reply?.inventory_observed && inventoryMatches(old.reply, route, view)
        && old.reply.credential_generation === reply.credential_generation ? old : undefined;
    return { ...retained, reply: retained?.reply ?? reply, reuseNote, retry: true,
        unavailableReason: causeText(reply.cause_type, reply.cause_detail),
        retainedStatus: retained ? 'stale' : 'unavailable' };
}
export function newerInventory(prior: Inventory | undefined, next: Inventory): Inventory {
    const a = prior?.reply, b = next.reply;
    const sameIdentity = a && b && a.account_id === b.account_id && a.route_instance_id === b.route_instance_id
        && a.route_type_id === b.route_type_id && a.route_generation === b.route_generation
        && a.config_revision === b.config_revision && a.credential_reference_id === b.credential_reference_id
        && a.credential_generation === b.credential_generation && a.source_id === b.source_id;
    if (sameIdentity && Date.parse(a.observed_at) > Date.parse(b.observed_at))
        return next.reuseNote ? { ...prior!, reuseNote: next.reuseNote } : prior!;
    return next;
}
type Preview = (view: ProviderTopology, config: Awaited<ReturnType<HostClient['readConfig']>>,
    route: ProviderTopologyRoute, value: Inventory) => void;
export async function observeComposerModels(client: HostClient, refresh: () => Promise<unknown>,
    prior: ReadonlyMap<string, Inventory>, force = false, preview?: Preview) {
    const [fresh, config] = await Promise.all([refresh(), client.readConfig()]);
    const view = fresh as ProviderTopology;
    const rows = await Promise.all(view.routes.map(async (route): Promise<readonly [
        string,
        Inventory
    ]> => {
        const candidate = prior.get(route.route_instance_id);
        const old = candidate?.reply && !inventoryMatches(candidate.reply, route, view) ? undefined : candidate;
        const cause = routeCause(route);
        const enabled = view.accounts.some(account => account.account_id === route.account_id && account.enabled) && route.enabled;
        if (!enabled)
            return [route.route_instance_id, {
                    unavailableReason: 'Account route is disabled.'
                }];
        if (cause)
            return [route.route_instance_id, {
                    ...old, unavailableReason: cause, retry: true
                }];
        if (!force && old?.reply && !old.retry && inventoryMatches(old.reply, route, view)
            && old.lastListedAt !== undefined && Date.now() - old.lastListedAt < successfulModelRefreshIntervalMs)
            return [route.route_instance_id, old];
        const ollama = route.route_type_id === 'RT-OLLAMA-LOCAL-PROXY'
            || route.route_type_id === 'RT-OLLAMA-SUBSCRIPTION-LOCAL-RELAY';
        const readRetained = async (): Promise<Inventory> => {
            try {
                const snapshot = await client.readSourceModels({
                    config_revision: view.config_revision, route: coordinateOf(route)
                });
                return projectRetainedComposerInventory(view, route, snapshot, old);
            } catch (error) {
                return { reuseNote: failureText(error) };
            }
        };
        // A cold picker can show saved models while discovery is in flight.
        // A slow retained read must never delay or replace a successful listing.
        let listed = false;
        const pending = ollama && preview && !old?.reply?.inventory_observed ? readRetained() : undefined;
        if (pending && preview) void pending.then(value => {
            if (!listed && value.reply && config.revision === view.config_revision)
                preview(view, config, route, value);
        });
        const failed = async (fallback: Inventory): Promise<readonly [string, Inventory]> => {
            if (!ollama) return [route.route_instance_id, fallback];
            const retained = await (pending ?? readRetained());
            if (retained.reply)
                return [route.route_instance_id, { ...retained,
                    retainedStatus: 'stale', retry: true, unavailableReason: fallback.unavailableReason }];
            if (retained.reuseNote) fallback = { ...fallback, reuseNote: retained.reuseNote };
            if (old?.reply?.inventory_observed && inventoryMatches(old.reply, route, view))
                return [route.route_instance_id, { ...fallback, retainedStatus: 'stale' }];
            return [route.route_instance_id, fallback];
        };
        try {
            const reply = await client.listSourceModels({
                command_id: crypto.randomUUID(), account_id: route.account_id, route_instance_id: route.route_instance_id,
                ...(force ? { force: true } : {})
            });
            if (!inventoryMatches(reply, route, view))
                return failed({ ...old, retry: true, reuseNote: modelInventoryReuseText(reply),
                    unavailableReason: 'Reading current route models…' });
            if (!reply.inventory_observed)
                return failed({ ...old, reply: old?.reply?.inventory_observed ? old.reply : reply, retry: true,
                    reuseNote: modelInventoryReuseText(reply), unavailableReason: causeText(reply.cause_type, reply.cause_detail) });
            const value = newerInventory(old, { reply, lastListedAt: Date.now(),
                reuseNote: modelInventoryReuseText(reply) });
            listed = true;
            if (config.revision === view.config_revision)
                preview?.(view, config, route, value);
            return [route.route_instance_id, value];
        }
        catch (error) {
            return failed({ ...old, retry: true, unavailableReason: failureText(error) });
        }
    }));
    const inventories = new Map<string, Inventory>(rows);
    return {
        view, config, inventories, retry: rows.some(([, value]) => value.retry)
    };
}

/** Typed qualification failure with the original authority reply kept intact.
 * Transport failures pass through unchanged (or in RequiredReadFailures.errors).
 */
export class ComposerModelsReadFailure extends Error {
    readonly cause: string;
    readonly route: RouteCoordinate | undefined;
    readonly evidence: unknown;
    constructor(cause: string, route: RouteCoordinate | undefined, evidence: unknown) {
        super('Required model inventory read failed.');
        this.cause = cause; this.route = route; this.evidence = evidence;
        this.name = 'ComposerModelsReadFailure';
    }
}
const coordinateOf = (route: ProviderTopologyRoute): RouteCoordinate => ({
    account_id: route.account_id, route_instance_id: route.route_instance_id,
    route_type_id: route.route_type_id, route_generation: route.generation,
    credential_reference_id: route.credential_reference_id
});
const sameCoordinate = (a: RouteCoordinate, b: RouteCoordinate) =>
    a.account_id === b.account_id && a.route_instance_id === b.route_instance_id
    && a.route_type_id === b.route_type_id && a.route_generation === b.route_generation
    && a.credential_reference_id === b.credential_reference_id;

/** Pure projection. Historical observation identity/revision/time are never upgraded. */
export function projectRetainedComposerInventory(view: ProviderTopology, route: ProviderTopologyRoute,
    retained: SourceModelsReadReply, prior?: Inventory): Inventory {
    const coordinate = coordinateOf(route), snapshot = retained.snapshot;
    const refuse = (cause: string): never => { throw new ComposerModelsReadFailure(cause, coordinate, retained); };
    if (retained.read_cause !== undefined) refuse(retained.read_cause);
    if (!sameCoordinate(snapshot.requested_route, coordinate)) refuse('route_mismatch');
    const resource = view.resources.find(item => item.route_instance_id === route.route_instance_id
        && item.generation === route.generation && item.active);
    const qualified = (observation: RouteObservation) =>
        sameCoordinate(observation.route, coordinate) && observation.configuration_revision > 0
        && observation.configuration_revision <= view.config_revision
        && Boolean(observation.observation_id) && observation.credential_generation > 0
        && (!resource?.credential_generation || observation.credential_generation === resource.credential_generation);
    const success = snapshot.last_success;
    if (success && (!qualified(success) || success.outcome !== 'success' || !success.finished_at
        || !Number.isFinite(Date.parse(success.finished_at))
        || success.model_count !== (success.models ?? []).length)) refuse('success_observation_unqualified');
    if (retained.inventory_observed !== Boolean(success)) refuse('inventory_observation_mismatch');
    if (!success) return { retained, retainedStatus: 'unavailable',
        unavailableReason: routeCause(route) ?? 'No retained model inventory has been observed.', retry: true };
    const credential = view.credentials.find(item => item.credential_reference_id === route.credential_reference_id
        && item.account_id === route.account_id);
    if (!credential?.source_id) refuse('credential_source_unqualified');
    const reply: SourceModelsReply = {
        schema_version: retained.schema_version, command_id: '', source_id: credential!.source_id,
        ...coordinate, config_revision: success.configuration_revision,
        credential_generation: success.credential_generation, observation_id: success.observation_id,
        observed_at: success.finished_at!, models: success.models ?? [], inventory_observed: true,
        served_from: 'retained'
    };
    const disabled = !route.enabled || !view.accounts.some(item => item.account_id === route.account_id && item.enabled);
    const stale = snapshot.stale || !snapshot.current;
    const reason = disabled ? 'Account route is disabled.' : routeCause(route)
        ?? (stale ? 'Retained model inventory is stale.' : undefined);
    // A retained read is not a successful list call. Carry its local timestamp only
    // for the very same observation; never start a discovery reuse window here.
    const lastListedAt = prior?.reply?.observation_id === success.observation_id
        && prior.reply.config_revision === success.configuration_revision
        && inventoryMatches(prior.reply, route, view) ? prior.lastListedAt : undefined;
    return { reply, retained, retainedStatus: stale ? 'stale' : 'current', lastListedAt,
        unavailableReason: reason, retry: stale || Boolean(reason),
        reuseNote: stale ? 'This list of models is out of date.'
            : snapshot.refreshing ? 'This list of models was read earlier. A new one is being read.' : 'This list of models was read earlier.' };
}

/** Reads every displayed topology route, including disabled/unavailable routes.
 * No store writes, discovery, local-age shortcut or publication. The caller must
 * check its guard again inside each eventual state updater.
 */
export async function readComposerModels(client: HostClient, freshTopology: ProviderTopology,
    prior: ReadonlyMap<string, Inventory>, guard: Pick<ReadGuard, 'check'>) {
    guard.check();
    const view = freshTopology;
    // Async closures also capture synchronous client throws as settled failures.
    const configRead = (async () => { guard.check(); return client.readConfig(); })();
    const routeReads = view.routes.map(async route => {
        guard.check();
        const retained = await client.readSourceModels({
            config_revision: view.config_revision, route: coordinateOf(route)
        });
        guard.check();
        return [route.route_instance_id, projectRetainedComposerInventory(view, route, retained,
            prior.get(route.route_instance_id))] as const;
    });
    const [configResult, rows] = await Promise.all([
        Promise.allSettled([configRead]), Promise.allSettled(routeReads)
    ]);
    guard.check();
    const errors: unknown[] = [];
    const config = configResult[0];
    if (config.status === 'rejected') errors.push(config.reason);
    else if (config.value.revision !== view.config_revision)
        errors.push(new ComposerModelsReadFailure('config_revision_mismatch', undefined, config.value));
    for (const row of rows) if (row.status === 'rejected') errors.push(row.reason);
    throwReadFailures(errors);
    // Narrowing here is explicit; all failures above have already been propagated.
    if (config.status !== 'fulfilled') throw config.reason;
    const inventories = new Map<string, Inventory>();
    for (const row of rows) if (row.status === 'fulfilled') inventories.set(...row.value);
    return { view, config: config.value, inventories,
        retry: [...inventories.values()].some(value => value.retry) };
}
