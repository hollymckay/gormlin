import { subscribePushedRead } from '../bridge/stateTopic';
import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { AlertChannel, AlertEventKind, AlertsView, AlertEvent, AlertCeiling, AlertApplyReceipt } from '../bridge/generated/alerts.gen';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor, type StateKind } from '../state-vocab';
import './AlertsCeilingsSurface.css';
import type { AlertNotifications } from './useAlertNotifications';
import { AlertActivity } from './AlertActivity';
import type { ActivationNotice } from './alertActivation';
import { AlertBadgePreview } from './AlertBadgePreview';
import { AlertEventMatrix, prefKey } from './AlertEventMatrix';
import { requestLimitScopeKey } from '../bridge/configClient';
import { TimeCeilingRow } from './TimeCeilingRow';
import { ceilingLaneText, MoneyCeilingRow, MoneyReasonRow } from './MoneyCeilingRow';
import { dateText } from './DAGJobsShared';
import { LANE_FILL, periodLabel, withPeriod } from './ceilingPeriod';
import { CeilingLaneGroups } from './CeilingLaneGroup';

/** When the ceilings were read, and why some are missing when the host reports a partial view. */
const observedText = (view: AlertsView): string => view.completeness === 'complete'
  ? `Observed ${dateText(view.as_of)}.`
  : `Observed ${dateText(view.as_of)}; some ceiling details are unavailable${view.reason ? `: ${view.reason}` : '.'}`;

function usagePercent(ceiling: AlertCeiling): number | undefined {
  const limit = ceiling.rule?.request_limit; const used = ceiling.summary?.occupied;
  if (!ceiling.rule?.enabled || limit === undefined || limit <= 0 || used === undefined || used < 0 || ceiling.summary?.completeness !== 'complete') return undefined;
  return Math.min(100, Math.max(0, (used / limit) * 100));
}

// Request-count units name the rule's own period ('requests / day') only when
// the rule repeats; a one-off window is just 'requests'.
function ceilingUnit(ceiling: AlertCeiling): string {
  const rule = ceiling.rule;
  if (!rule) return 'no rule';
  const period = periodLabel(rule.period);
  return period ? `requests / ${period}` : 'requests';
}

// The lane marker is a real observed status, not decoration: healthy/holding/
// failed reflect this row's own usagePercent, never a lane-identity colour.
function ceilingMarkerKind(ceiling: AlertCeiling): StateKind {
  const percent = usagePercent(ceiling);
  if (percent === undefined) return 'no-data';
  if (percent >= 100) return 'failed';
  if (percent >= 80) return 'holding';
  return 'healthy';
}

function CeilingRow({ ceiling }: { readonly ceiling: AlertCeiling }) {
  const percent = usagePercent(ceiling); const rule = ceiling.rule; const binding = ceiling.target;
  const used = ceiling.summary?.completeness === 'complete' ? String(ceiling.summary.occupied) : 'not measured';
  const ceilingValue = rule ? rule.enabled ? withPeriod(String(rule.request_limit), rule.period) : 'disabled' : 'no rule';
  const reason = ceiling.reason || ceiling.summary?.reason || 'Stop dispatching new tasks. A throttled lane fails mid-run otherwise.';
  const moneyCeilings = ceiling.money_ceilings?.length ? ceiling.money_ceilings : ceiling.money_rule ? [{ rule: ceiling.money_rule, summary: ceiling.money_summary, reason: ceiling.money_reason }] : [];
  // With no money entry the host's money reason (an unusable saved rule) has no row of its own to carry it.
  const moneyReason = moneyCeilings.length === 0 ? ceiling.money_reason : undefined;
  const showCount = Boolean(rule || (!ceiling.time_rule && !ceiling.time_reason && moneyCeilings.length === 0 && !moneyReason));
  return <>{showCount && <div className="alertsCeilings__ceilingRow" role="row">
    <span className="alertsCeilings__lane" role="rowheader"><StatusIndicator className="alertsCeilings__laneMark" state={stateFor(ceilingMarkerKind(ceiling))} showWord={false} /><span><strong>{binding.label || binding.model}</strong><small>{ceilingLaneText(binding, 'Requests')}</small></span></span>
    <span className="alertsCeilings__unit" role="cell">{ceilingUnit(ceiling)}</span>
    <span className="alertsCeilings__limitCell" role="cell"><span className="alertsCeilings__limit">{ceilingValue}</span></span>
    <span className="alertsCeilings__used" role="cell">{percent === undefined ? <span className="alertsCeilings__unknownValue">{used}</span> : <><span className={`alertsCeilings__track ${LANE_FILL[binding.scope.intended_class] ?? ''}`} role="progressbar" aria-label={`Request ceiling for ${binding.label || binding.model}`} aria-valuetext={`${used} of ${rule!.request_limit} requests`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={percent}><span style={{ width: `${percent}%` }} /></span><span>{used}</span></>}</span>
    <span className="alertsCeilings__onHit" role="cell">{reason}</span>
  </div>}{(ceiling.time_rule || ceiling.time_reason) && <TimeCeilingRow ceiling={ceiling} />}{moneyCeilings.map((money, index) => <MoneyCeilingRow key={`${money.rule.policy_id}-${money.rule.currency}-${index}`} target={ceiling.target} ceiling={money} />)}{moneyReason && <MoneyReasonRow target={ceiling.target} reason={moneyReason} />}</>;
}

export function AlertsCeilingsSurface({ client, active, notifications, activation, onOpenEvent, onOpenUsage }: { readonly client: HostClient; readonly active: boolean; readonly onOpenUsage?: () => void; readonly notifications?: AlertNotifications; readonly activation?: ActivationNotice | null; readonly onOpenEvent?: (event: AlertEvent) => void }) {
  const [view, setView] = useState<AlertsView | null>(null);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const [reading, setReading] = useState(false);
  const saveInFlight = useRef(false);
  const readInFlight = useRef(false);
  const readEpoch = useRef(0);
  const refresh = useCallback(async (clearError = true) => {
    const epoch = ++readEpoch.current;
    readInFlight.current = true;
    setReading(true);
    if (clearError) setError('');
    try {
      const result = await client.readAlerts();
      if (epoch === readEpoch.current) setView(result);
    } catch (cause) {
      if (epoch === readEpoch.current) { setView(null); setError(cause instanceof Error ? cause.message : 'Alerts authority did not answer.'); }
    } finally {
      if (epoch === readEpoch.current) { readInFlight.current = false; setReading(false); }
    }
  }, [client]);
  useEffect(() => {
    setView(null);
    if (!active) return;
    const stop = subscribePushedRead(client, 'alerts', () => refresh());
    return () => { ++readEpoch.current; stop(); };
  }, [active, refresh, client]);
  const preferences = useMemo(() => new Map(view?.preferences.map((item) => [prefKey(item.event_kind, item.channel), item.enabled])), [view]);
  const channels = useMemo(() => new Map(view?.channels.map((item) => [item.channel, item])), [view]);
  const badge = view?.badge;
  const toggle = async (kind: AlertEventKind, channel: AlertChannel) => {
    const key = prefKey(kind, channel);
    const enabled = preferences.get(key);
    if (!active || !view || notifications?.stale || saveInFlight.current || readInFlight.current || enabled === undefined || channels.get(channel)?.supported !== true) return;
    saveInFlight.current = true;
    setSaving(true);
    setError('');
    try {
      const receipt: AlertApplyReceipt = await client.applyAlertPreference({ event_kind: kind, channel, enabled: !enabled });
      await refresh(false);
      if (receipt.outcome !== 'applied') setError((current) => [receipt.message || 'Alert preference was not applied.', current].filter(Boolean).join(' '));
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Alert preference could not be saved.');
      await refresh(false);
    } finally { saveInFlight.current = false; setSaving(false); }
  };
  return <section className="alertsCeilings" aria-labelledby="alerts-ceilings-heading">
    <header className="adminView__pageHeader"><h1 id="alerts-ceilings-heading">Alerts &amp; Ceilings</h1><p title="Choose which events reach you when the window isn’t focused, and review the ceiling for each lane.">Pick which events reach you and review each lane's ceiling.</p></header>
    {error && <p className="alertsCeilings__error" role="alert"><CodedMessage text={error} /></p>}
    <AlertBadgePreview badge={badge} capability={channels.get('badge')} stale={notifications?.stale ?? !view} />
    {onOpenEvent && <AlertActivity view={view} loading={!view && !error} stale={notifications?.stale} activation={activation} onOpenEvent={onOpenEvent} />}
    <AlertEventMatrix view={view} preferences={preferences} channels={channels} busy={!active || saving || reading || Boolean(notifications?.stale)} onToggle={(kind, channel) => void toggle(kind, channel)} />
    <section className="alertsCeilings__block" aria-labelledby="alerts-ceilings-heading-table"><div className="alertsCeilings__sectionTitle"><h2 id="alerts-ceilings-heading-table" tabIndex={-1}>Ceilings, per lane</h2></div><div className="alertsCeilings__ceilingTable" role="table" tabIndex={0} aria-label="Observed ceilings by lane"><div className="alertsCeilings__ceilingRow alertsCeilings__ceilingHead" role="row"><span role="columnheader">Lane</span><span role="columnheader">Measured in</span><span role="columnheader">Ceiling</span><span role="columnheader">Used this period</span><span role="columnheader">When it’s reached</span></div>{view?.ceilings.length ? <CeilingLaneGroups ceilings={view.ceilings} renderRow={(ceiling) => <CeilingRow key={requestLimitScopeKey(ceiling.target.scope)} ceiling={ceiling} />} /> : <div role="row"><span role="cell" aria-colspan={5} className="alertsCeilings__empty">{!view ? reading ? 'Reading host ceilings…' : 'Host ceilings are unavailable.' : view.completeness === 'partial' ? view.reason || 'Current model inventory is unavailable.' : view.reason || 'No provider is connected yet.'}</span></div>}</div><div className="alertsCeilings__observation"><button type="button" className="alertsCeilings__refresh" onClick={() => void refresh()} disabled={!active || saving || reading}>Refresh</button>{onOpenUsage && <button type="button" className="alertsCeilings__refresh" onClick={onOpenUsage}>Review usage</button>}<p className="alertsCeilings__asOf">{view ? observedText(view) : 'Host ceiling state is unavailable.'}</p></div></section>
  </section>;
}
