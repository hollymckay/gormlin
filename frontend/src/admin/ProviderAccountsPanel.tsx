import { useCallback, useEffect, useRef, useState } from 'react';
import { createPushedReadController } from '../bridge/stateTopic';
import type { HostClient } from '../bridge/client';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { ProviderAccountModels } from './ProviderAccountModels';
import { ProviderAccountShortname } from './ProviderAccountShortname';
import { ProviderAccountFullWindow } from './ProviderAccountFullWindow';
import { ProviderAccountImageGeneration } from './ProviderAccountImageGeneration';
import { ProviderAddAccountForm } from './ProviderAddAccountForm';
import { ProviderAccountActions } from './ProviderAccountActions';
import { ProviderAccountPlanCredit } from './ProviderAccountPlanCredit';
import { accountSource, type AccountSource } from './providerAccountSource';
import { providerAccountRows, providerName, providerRouteReadinessText, routeKind, runtimeState, type ProviderAccountRow } from './providerAccounts';
import type { ProviderTopologyObservation } from './providerTopologyObservation';
import type { ConfigAccount } from '../bridge/configClient';
import { useAddAccount } from './useAddAccount';
import { adminErrorText } from './adminErrorText';
import { PlanCreditDisplay } from '../usage/PlanCreditDisplay';
import { CompatAccountSection } from './CompatAccountSection';
import { CompatHostForm } from './CompatHostForm';
import { CompatPriceWarning, compatAccountNeedsPrice } from './CompatPriceWarning';
import { useCompatConnect } from './useCompatConnect';
import { COMPAT_ROUTE_TYPE_ID } from '../bridge/compatConnect';
import './providerAccounts.css';
import './compatHost.css';

/*
 * Providers: the accounts Gormlin has, each with a state, its models, and an
 * Add account form. State is a glyph and a word on the thing it describes.
 * A refusal is one line on the row that was refused. Identities stay behind
 * a Details disclosure. Nothing here explains what a control will not do.
 */

export function ProviderAccountsPanel({ client, observation }: {
  readonly client: HostClient; readonly observation: ProviderTopologyObservation;
}) {
  const [adding, setAdding] = useState(false);
  const [addingCompat, setAddingCompat] = useState(false);
  const [accountConfig, setAccountConfig] = useState<{ revision: number; accounts: readonly ConfigAccount[] } | null>(null);
  const [accountConfigError, setAccountConfigError] = useState<string | null>(null);
  const view = observation.view;
  const rows = view ? providerAccountRows(view) : [];
  const accountIds = rows.map((row) => row.account.account_id).join('|');
  const taken = rows.map((row) => row.account.label);

  const revision = view?.config_revision ?? 0;
  const refreshAccountConfig = useCallback(async (): Promise<boolean> => {
    try {
      const config = await client.readConfig();
      setAccountConfig({ revision: config.revision, accounts: config.accounts }); setAccountConfigError(null); return true;
    } catch (error) {
      setAccountConfigError(adminErrorText(error, 'Account names could not be read.')); return false;
    }
  }, [client]);
  useEffect(() => { void refreshAccountConfig(); }, [refreshAccountConfig, view?.config_revision, accountIds]);
  // Shortnames come from the config: a revision applied elsewhere re-reads them (the first read is the line above).
  useEffect(() => createPushedReadController(client, 'config', async () => { await refreshAccountConfig(); }, { initialRead: false }).dispose, [client, refreshAccountConfig]);

  return <section className="providerAccounts" aria-label="Provider accounts">
    <header className="providerAccounts__header">
      <span className="providerAccounts__runtime" title={view ? `Configuration revision ${view.config_revision}; runtime revision ${view.runtime_revision}` : undefined}>
        <StatusIndicator state={runtimeState(view, observation.stale)} />
        <span>{view ? (view.accounts.length === 0 && view.runtime_state === 'active' ? 'Nothing configured' : view.runtime_state.replace('_', ' ')) : observation.busy ? 'Reading provider status' : 'Provider status not read yet'}</span>
      </span>
      <button type="button" className="providerAccounts__refresh" disabled={observation.busy}
        onClick={() => { void observation.refresh().catch(() => undefined); void refreshAccountConfig(); }}>Refresh</button>
      {!adding && <button type="button" className="providerAccounts__primary" onClick={() => setAdding(true)}>Add account</button>}
      {!addingCompat && <button type="button" onClick={() => setAddingCompat(true)}>Add an OpenAI-compatible host</button>}
    </header>
    {observation.error && <p className="providerAccounts__cause" role="alert"><StatusIndicator state={stateFor('failed')} showWord={false} />{observation.error}</p>}
    {accountConfigError && <p className="providerAccounts__cause" role="alert">Account shortnames unavailable: {accountConfigError}</p>}
    {adding && <AddAccountArea client={client} revision={revision} taken={taken} adding={adding} view={view ?? null}
      refreshTopology={observation.refresh} onDone={() => setAdding(false)} />}
    {addingCompat && <CompatArea client={client} refreshTopology={observation.refresh} onDone={() => setAddingCompat(false)} />}

    <ul className="providerAccounts__list providerAccounts__accounts">
      {rows.map((row) => <AccountRow key={row.account.account_id} row={row} client={client} revision={view?.config_revision ?? 0}
        shortname={accountConfig?.accounts.find((account) => account.account_id === row.account.account_id)}
        shortnameRevision={accountConfig?.revision ?? 0} onShortnameSaved={refreshAccountConfig}
        source={accountSource(view ?? null, row)}
        refreshTopology={observation.refresh}
        modelIds={(view?.bindings ?? []).filter((b) => b.account_id === row.account.account_id).map((b) => b.vendor_model_id)}
        onChanged={async () => { await observation.refresh().catch(() => undefined); await refreshAccountConfig(); }} />)}
      {rows.length === 0 && view && <li className="providerAccounts__row"><StatusIndicator state={stateFor('empty')} showWord={false} /><span>No providers</span></li>}
      {!view && <li className="providerAccounts__row"><StatusIndicator state={stateFor(observation.busy ? 'loading' : 'no-data')} /></li>}
    </ul>

  </section>;
}

function AccountRow({ row, client, revision, shortname, shortnameRevision, onShortnameSaved, source, refreshTopology, modelIds, onChanged }: {
  readonly row: ProviderAccountRow; readonly client: HostClient; readonly revision: number;
  readonly shortname?: ConfigAccount; readonly shortnameRevision: number; readonly onShortnameSaved: () => Promise<boolean>;
  readonly source: AccountSource; readonly refreshTopology: ProviderTopologyObservation['refresh']; readonly onChanged: () => Promise<unknown>; readonly modelIds: readonly string[];
}) {
  const compatRoute = row.routes.find(({ route }) => route.route_type_id === COMPAT_ROUTE_TYPE_ID && route.compat);
  const [priceOpen, setPriceOpen] = useState(false);
  const [signIns, setSignIns] = useState(0);
  const detailsRef = useRef<HTMLDetailsElement>(null);
  const openPrice = () => { if (detailsRef.current) detailsRef.current.open = true; setPriceOpen(true); };
  const label = generatedCollisionLabel(row, shortname) ?? row.account.label;
  const ollamaSubscription = row.routes.some(({ route }) => route.route_type_id === 'RT-OLLAMA-SUBSCRIPTION-CLOUD-HTTP'
    || route.route_type_id === 'RT-OLLAMA-SUBSCRIPTION-LOCAL-RELAY');
  return <li className="providerAccounts__row providerAccounts__account">
    <details ref={detailsRef}>
      <summary>
        <StatusIndicator state={row.state} />
        <strong>{label}</strong>
        <span className="providerAccounts__meta">{row.provider}{row.kind ? ` · ${row.kind}` : ''}</span>
        {source.summary && <span className="providerAccounts__meta">{source.summary}</span>}
        {row.payer && <span className="providerAccounts__meta">Payer: {row.payer}</span>}
        {row.routes.length > 1 && <span className="providerAccounts__meta">{row.routes.length} routes</span>}
        {row.routes.map((route) => <span key={route.route.route_instance_id} className="providerAccounts__readiness">
          {providerRouteReadinessText(route)}
        </span>)}
        {row.note && <span className="providerAccounts__cause">{row.note}</span>}
        {source.notice && <span className="providerAccounts__cause" role="status">{source.notice}</span>}
        {compatAccountNeedsPrice(compatRoute?.route.compat) && <CompatPriceWarning onSetPrice={openPrice} />}
      </summary>
      <div className="providerAccounts__accountSettings">
        {shortname ? <ProviderAccountShortname client={client} accountId={row.account.account_id} accountLabel={shortname.shortname} value={shortname.shortname}
          explicit={shortname.shortname_explicit} onSaved={onShortnameSaved} />
          : <span className="providerAccounts__meta">Account shortname {accountConfigLabelMissing(row.account.account_id, shortnameRevision)}</span>}
        {shortname && row.routes.some(({ route }) => route.route_type_id === 'RT-OPENAI-API-HTTP') &&
          <ProviderAccountFullWindow client={client} accountId={row.account.account_id} accountLabel={shortname.shortname}
            value={shortname.full_input_window} onSaved={onShortnameSaved} />}
        {shortname && row.routes.some(({ route }) => route.route_type_id === 'RT-OPENAI-API-HTTP') &&
          <ProviderAccountImageGeneration client={client} accountId={row.account.account_id} accountLabel={shortname.shortname}
            value={shortname.image_generation} onSaved={onShortnameSaved} />}
        {ollamaSubscription &&
          <ProviderAccountPlanCredit client={client} account={row.account} onSaved={refreshTopology} />}
        <ProviderAccountActions client={client} row={row} source={source} onChanged={onChanged}
          onSignedIn={async () => { await onChanged(); setSignIns((count) => count + 1); }} />
      </div>
      {compatRoute?.route.compat && <CompatAccountSection client={client} accountID={row.account.account_id} compat={compatRoute.route.compat}
        models={modelIds} onProbed={onChanged} priceOpen={priceOpen} onPriceOpen={setPriceOpen} />}
      <ProviderAccountModels client={client} row={row} revision={revision} signIns={signIns} refreshTopology={refreshTopology} />
      <details className="providerAccounts__identity"><summary>Details Gormlin keeps</summary>
        <dl>
          <div><dt>Account</dt><dd>{label} · <code>{row.account.account_id}</code></dd></div>
          <div><dt>Purpose</dt><dd>{row.account.purpose}</dd></div>
          {source.detail && <div><dt>Credential</dt><dd>{source.detail}</dd></div>}
          {row.routes.map(({ route, payer }) => <div key={route.route_instance_id}><dt>Route {route.label === row.account.label && row.routes.length === 1 ? label : route.label}</dt>
            <dd><code>{route.route_type_id}</code> · generation {route.generation} · <code>{route.route_instance_id}</code>
              {' · credential '}<code>{route.credential_reference_id}</code>{payer ? ` · payer ${payer}` : ''}</dd></div>)}
        </dl>
      </details>
    </details>
    {ollamaSubscription && row.account.plan_credit_plan && row.account.plan_credit_plan !== 'free' && row.account.plan_credit &&
      <div className="providerAccounts__accountPlanCredit"><PlanCreditDisplay projection={row.account.plan_credit} /></div>}
    {ollamaSubscription && row.account.plan_credit_plan === 'free' &&
      <p className="providerAccounts__accountPlanCredit providerAccounts__accountPlanCredit--note">Free plan · no published dollar credit; no meter is shown.</p>}
    {ollamaSubscription && row.account.plan_credit_plan && row.account.plan_credit_plan !== 'free' && !row.account.plan_credit &&
      <p className="providerAccounts__accountPlanCredit providerAccounts__accountPlanCredit--note">{row.account.plan_credit_billing_day === undefined
        ? 'Billing day not set; period spend is unavailable.' : 'Plan is set; period spend is not available yet.'}</p>}
  </li>;
}

function generatedCollisionLabel(row: ProviderAccountRow, shortname?: ConfigAccount): string | undefined {
  if (!shortname || shortname.shortname_explicit || row.routes.length !== 1 || !row.kind) return undefined;
  const route = row.routes[0].route;
  const provider = providerName(route.route_type_id);
  const kind = routeKind(route.route_type_id);
  if (!kind || row.account.purpose !== kind || route.label !== row.account.label) return undefined;
  const base = `${provider} ${kind}`;
  const suffix = row.account.label.startsWith(`${base} `) ? row.account.label.slice(base.length + 1) : '';
  if (!/^\d+$/.test(suffix) || Number(suffix) < 2 || String(Number(suffix)) !== suffix) return undefined;
  const expected = `${provider} · ${kind} · connection ${suffix}`;
  return shortname.shortname === expected ? expected : undefined;
}

function accountConfigLabelMissing(accountId: string, revision: number): string {
  return revision > 0 ? `is not projected for ${accountId}.` : 'is loading from host configuration.';
}

function AddAccountArea({ client, revision, taken, adding, view, refreshTopology, onDone }: {
  readonly client: HostClient; readonly view: ProviderTopologyObservation['view'];
  readonly revision: number; readonly taken: readonly string[]; readonly adding: boolean;
  readonly refreshTopology: ProviderTopologyObservation['refresh']; readonly onDone: () => void;
}) {
  const account = useAddAccount(client, adding, revision, taken, refreshTopology, false, view);
  return adding ? <ProviderAddAccountForm account={account} onDone={onDone} /> : null;
}

function CompatArea({ client, refreshTopology, onDone }: {
  readonly client: HostClient; readonly refreshTopology: ProviderTopologyObservation['refresh']; readonly onDone: () => void;
}) {
  const compat = useCompatConnect(client, refreshTopology);
  return <CompatHostForm compat={compat} onDone={onDone} />;
}
