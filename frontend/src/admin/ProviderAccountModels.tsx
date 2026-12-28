import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { ProviderModel } from '../bridge/generated/providers.gen';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { modelInventoryCauseText, modelInventoryReuseText, modelNoteText } from '../bridge/modelInventoryText';
import type { ProviderAccountRow, ProviderRouteRow } from './providerAccounts';
import { publishRouteModelInventory } from '../bridge/routeModelInventoryEvents';
import { adminErrorText } from './adminErrorText';
import { OllamaModelPull } from './OllamaModelPull';
import { routeKind } from './providerAccounts';

// Provider inventory is retained for one account route and credential
// generation. Reading it neither configures models nor starts a paid message.
type Listing = { readonly state: 'loading' | 'success' | 'failed';
  readonly models?: readonly ProviderModel[]; readonly cause?: string;
  readonly reuseNote?: string; readonly accountID: string; readonly referenceID: string; readonly typeID: string; readonly scope: string };
const failureLine = (error: unknown) => adminErrorText(error, 'Model inventory was not reached.');

export function ProviderAccountModels({ client, row, revision, signIns, refreshTopology }: {
  readonly client: HostClient; readonly row: ProviderAccountRow; readonly revision: number;
  /** How often the person has signed this account in on this page. */
  readonly signIns: number;
  readonly refreshTopology: () => Promise<unknown>;
}) {
  const [listings, setListings] = useState<Readonly<Record<string, Listing>>>({});
  const tickets = useRef(new Map<string, number>());
  const generation = useRef(0);
  // Config revisions and route generations alone do not change the evidence
  // identity; route type and the active credential generation do.
  const scope = JSON.stringify(row.routes.map(({ route, credentialGeneration }) =>
    [route.route_instance_id, route.account_id, route.route_type_id, route.credential_reference_id, credentialGeneration ?? null]));
  useEffect(() => {
    generation.current += 1; tickets.current.clear();
    setListings((prior) => Object.fromEntries(Object.entries(prior).map(([id, listing]) =>
      [id, listing.scope !== scope && listing.state === 'loading'
        ? { ...listing, state: listing.models ? 'success' : 'failed', cause: 'Provider settings changed while models were being read. Refresh models to try again.' }
        : listing])));
  }, [scope]);

  const find = useCallback(async ({ route, credentialGeneration }: ProviderRouteRow, force = false) => {
    const id = route.route_instance_id, epoch = generation.current;
    const mine = (tickets.current.get(id) ?? 0) + 1;
    tickets.current.set(id, mine);
    const identity = { accountID: route.account_id, referenceID: route.credential_reference_id, typeID: route.route_type_id };
    setListings((prior) => ({ ...prior, [id]: { ...prior[id], ...identity, scope, state: 'loading', cause: undefined } }));
    try {
      const reply = await client.listSourceModels({ command_id: crypto.randomUUID(),
        account_id: row.account.account_id, route_instance_id: id, ...(force ? { force: true } : {}) });
      if (epoch !== generation.current || mine !== tickets.current.get(id)) return;
      const sameRoute = reply.account_id === route.account_id && reply.route_instance_id === id
        && reply.route_type_id === route.route_type_id && reply.credential_reference_id === route.credential_reference_id;
      const sameCredentialGeneration = credentialGeneration !== undefined && credentialGeneration > 0
        && reply.credential_generation === credentialGeneration;
      const exactSnapshot = reply.route_generation === route.generation && reply.config_revision === revision
        && (credentialGeneration === undefined || reply.credential_generation === credentialGeneration);
      if (!sameRoute || (!sameCredentialGeneration && !exactSnapshot)) {
        setListings((prior) => ({ ...prior, [id]: { ...prior[id], ...identity, scope: `${scope}:stale`,
          state: 'success', reuseNote: modelInventoryReuseText(reply) } }));
        await refreshTopology().catch(() => undefined);
        return;
      }
      if (!reply.inventory_observed) {
        setListings((prior) => ({ ...prior, [id]: { ...prior[id], ...identity, scope, state: 'failed',
          cause: modelInventoryCauseText(reply.cause_type, reply.cause_detail) ??
            (force ? 'Could not refresh models; see the provider log for details.' : undefined),
          reuseNote: modelInventoryReuseText(reply) } }));
        await refreshTopology().catch(() => undefined);
        return;
      }
      publishRouteModelInventory(reply);
      setListings((prior) => ({ ...prior, [id]: { ...identity, scope, state: 'success', models: reply.models,
        reuseNote: modelInventoryReuseText(reply) } }));
      await refreshTopology().catch(() => undefined);
    } catch (error) {
      if (epoch === generation.current && mine === tickets.current.get(id)) setListings((prior) => ({ ...prior,
        [id]: { ...prior[id], ...identity, scope, state: 'failed', cause: failureLine(error) } }));
      await refreshTopology().catch(() => undefined);
    }
  }, [client, refreshTopology, revision, row.account.account_id, scope]);

  useEffect(() => {
    void Promise.all(row.routes.filter(item => item.active).map(item => find(item)));
  }, [row.account.account_id, scope]);

  // The sign-in has just read the list again; show that one instead of the one before it.
  useEffect(() => {
    if (signIns > 0) void Promise.all(row.routes.filter(item => item.active).map(item => find(item)));
  }, [signIns]);

  return <div className="providerAccounts__models">
    {row.routes.map((routeRow) => {
      const { route, payer, state: topologyState, cause, active } = routeRow;
      const listing = listings[route.route_instance_id];
      const currentListing = listing?.scope === scope ? listing : undefined;
      const staleListing = listing !== undefined && currentListing === undefined;
      const state = !route.enabled || route.availability === 'disabled' || route.availability === 'unavailable'
        ? stateFor('unavailable')
        : active && currentListing?.state === 'success' ? stateFor('completed')
          : active && currentListing?.state === 'failed' && currentListing.cause ? stateFor('failed')
            : active && currentListing?.state === 'loading' ? stateFor('loading') : topologyState;
      return <section key={route.route_instance_id} className="providerAccounts__routeModels"
        aria-label={`${route.label} models`}>
        <div className="providerAccounts__routeHeader">
          <StatusIndicator state={state} />
          <strong>{route.label}</strong>
          {currentListing?.state === 'success' && <span className="providerAccounts__meta">Model inventory available</span>}
          {listing?.reuseNote && <span className="providerAccounts__meta" role="status">{listing.reuseNote}</span>}
          {payer && <span className="providerAccounts__meta">Payer: {payer}</span>}
          <button type="button" disabled={listing?.state === 'loading'}
            onClick={() => void find(routeRow, true)}>{listing?.state === 'loading' ? 'Finding…' : 'Refresh models'}</button>
        </div>
        {cause && <span className="providerAccounts__cause">{cause}</span>}
        {staleListing && <span className="providerAccounts__meta" role="status">
          Provider settings changed since these models were observed. Refresh models to update the list.
        </span>}
        {routeKind(route.route_type_id) === 'local' && <OllamaModelPull client={client} onPulled={() => void find(routeRow, true)} />}
        {currentListing?.state === 'failed' && currentListing.cause && <span className="providerAccounts__cause" role="alert">
          <StatusIndicator state={stateFor('failed')} showWord={false} />{currentListing.cause}</span>}
        {currentListing?.models !== undefined && <ul className="providerAccounts__list providerAccounts__found"
          aria-label={`Models ${route.label} lists`}>
          {currentListing?.models?.length === 0 && <li><StatusIndicator state={stateFor('empty')} /></li>}
          {currentListing?.models?.map((model) => <li key={model.id} data-unavailable={model.unavailable_reason ? '' : undefined}>
            <strong>{model.display_name ?? model.id}</strong>
            {model.display_name && model.display_name !== model.id && <code>{model.id}</code>}
            {model.unavailable_reason && <span className="providerAccounts__cause" title={model.unavailable_reason}>{modelNoteText(model.unavailable_reason) ?? model.unavailable_reason}</span>}
          </li>)}
        </ul>}
      </section>;
    })}
  </div>;
}
