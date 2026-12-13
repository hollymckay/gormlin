import { CodedMessage } from '../shell/CodedMessage';
import { useCallback, useEffect, useRef, useState, type ReactElement } from 'react';
import type { HostClient } from '../bridge/client';
import { PricingEstimateCard } from './PricingEstimateCard';
import { PricingSnapshotHistory } from './PricingSnapshotHistory';
import { PricingSourceCard } from './PricingSourceCard';
import type { PricingEstimate, PricingRefreshPolicy, PricingSnapshot, PricingSnapshotMetadata, PricingStatus, PricingVendor } from '../bridge/generated/pricing.gen';
import { pricingVendorName } from './pricingClient';
import { mergeSnapshotRows, type SnapshotHistoryRead } from './pricingHistoryState';
import './pricing.css';

const vendors: readonly PricingVendor[] = ['openai', 'anthropic', 'gemini', 'ollama', 'fireworks'];

function duration(seconds: number): string {
  if (seconds % 86400 === 0) return `${seconds / 86400} days`;
  if (seconds % 3600 === 0) return `${seconds / 3600} hours`;
  if (seconds % 60 === 0) return `${seconds / 60} minutes`;
  return `${seconds} seconds`;
}

function refreshPolicyText(policy: PricingRefreshPolicy | undefined): string {
  if (!policy) return 'Automatic refresh policy was not reported by the host.';
  if (!policy.enabled) return 'Automatic refresh is disabled by the host.';
  return `The host checks at startup and every ${duration(policy.check_interval_seconds)}. A source is refreshed when its last successful snapshot is older than ${duration(policy.max_age_seconds)}; failed sources are retried at the next scheduled check.`;
}

export function PricingPanel({ client }: { readonly client: HostClient }): ReactElement {
  const [status, setStatus] = useState<readonly PricingStatus[] | null>(null);
  const [refreshPolicy, setRefreshPolicy] = useState<PricingRefreshPolicy>();
  const [snapshots, setSnapshots] = useState<Partial<Record<PricingVendor, readonly PricingSnapshotMetadata[]>>>({});
  const [nextCursor, setNextCursor] = useState<Partial<Record<PricingVendor, string>>>({});
  const [historyReads, setHistoryReads] = useState<Partial<Record<PricingVendor, SnapshotHistoryRead>>>({});
  const historyLoadedOnce = useRef<Partial<Record<PricingVendor, boolean>>>({});
  const [snapshotDetail, setSnapshotDetail] = useState<PricingSnapshot | null>(null);
  const [detailBusy, setDetailBusy] = useState('');
  const detailEpoch = useRef(0);
  const [selectedSnapshot, setSelectedSnapshot] = useState('');
  const [estimateId, setEstimateId] = useState('');
  const [estimate, setEstimate] = useState<PricingEstimate | null>(null);
  const [recalculated, setRecalculated] = useState<PricingEstimate | null>(null);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const requestEpoch = useRef(0);
  const estimateIdRef = useRef('');
  const selectedSnapshotRef = useRef('');
  const estimateRef = useRef<PricingEstimate | null>(null);

  const isCurrent = (epoch: number): boolean => requestEpoch.current === epoch;
  const begin = (message: string): number => {
    const epoch = ++requestEpoch.current;
    setBusy(message);
    setError('');
    return epoch;
  };

  const readHistoryPage = async (
    epoch: number,
    vendor: PricingVendor,
    preferred: readonly PricingSnapshotMetadata[] = [],
  ): Promise<void> => {
    try {
      const page = await client.pricingSnapshots(vendor);
      if (!isCurrent(epoch)) return;
      historyLoadedOnce.current[vendor] = true;
      setSnapshots((previous) => ({
        ...previous,
        [vendor]: mergeSnapshotRows([...preferred, ...page.snapshots], previous[vendor] ?? []),
      }));
      setNextCursor((previous) => ({ ...previous, [vendor]: page.next_cursor ?? '' }));
      setHistoryReads((previous) => ({ ...previous, [vendor]: { state: 'loaded' } }));
    } catch (cause) {
      if (isCurrent(epoch)) {
        const message = cause instanceof Error ? cause.message : `${pricingVendorName(vendor)} snapshot history could not be read.`;
        setHistoryReads((previous) => ({ ...previous, [vendor]: { state: 'unavailable', message } }));
      }
    }
  };

  const load = useCallback(async () => {
    const epoch = begin('Reading published pricing.');
    const statusRead = client.pricingStatus().then((result) => {
      if (isCurrent(epoch)) {
        setStatus(result.sources);
        setRefreshPolicy(result.refresh_policy);
      }
    }).catch((cause: unknown) => {
      if (isCurrent(epoch)) setError(cause instanceof Error ? cause.message : 'Pricing status could not be read.');
    });
    try {
      await Promise.all([statusRead, ...vendors.map((vendor) => readHistoryPage(epoch, vendor))]);
    } finally {
      if (isCurrent(epoch)) setBusy('');
    }
  }, [client]);

  useEffect(() => {
    void load();
    return () => { requestEpoch.current += 1; };
  }, [load]);

  const refresh = async (vendor: PricingVendor): Promise<void> => {
    const epoch = begin(`Refreshing ${vendor} published prices…`);
    try {
      const result = await client.refreshPricing(vendor);
      if (!isCurrent(epoch)) return;
      setStatus((previous) => previous?.map((row) => row.vendor_id === vendor ? result.status : row) ?? [result.status]);
      if (result.snapshot) {
        const newest = metadataOf(result.snapshot);
        setSnapshots((previous) => ({ ...previous, [vendor]: mergeSnapshotRows([newest], previous[vendor] ?? []) }));
        if (!historyLoadedOnce.current[vendor]) await readHistoryPage(epoch, vendor, [newest]);
      } else {
        await readHistoryPage(epoch, vendor);
      }
    } catch (cause) {
      if (isCurrent(epoch)) setError(cause instanceof Error ? cause.message : `${vendor} refresh could not be completed.`);
    } finally {
      if (isCurrent(epoch)) setBusy('');
    }
  };

  const inspect = async (): Promise<void> => {
    const id = estimateId.trim();
    if (!id) return;
    const epoch = begin('Reading retained estimate…');
    setRecalculated(null);
    try {
      const result = await client.pricingEstimate(id);
      if (!isCurrent(epoch) || estimateIdRef.current.trim() !== id) return;
      estimateRef.current = result;
      setEstimate(result);
    } catch (cause) {
      if (isCurrent(epoch)) setError(cause instanceof Error ? cause.message : 'Retained estimate could not be read.');
    } finally {
      if (isCurrent(epoch)) setBusy('');
    }
  };

  const recalculate = async (): Promise<void> => {
    const retained = estimateRef.current;
    const snapshotId = selectedSnapshotRef.current;
    if (!retained || !snapshotId) return;
    const epoch = begin('Recalculating against the selected snapshot…');
    try {
      const result = await client.recalculatePricing(retained.estimate_id, snapshotId);
      if (!isCurrent(epoch)
        || selectedSnapshotRef.current !== snapshotId
        || estimateRef.current?.estimate_id !== retained.estimate_id) return;
      setRecalculated(result);
    } catch (cause) {
      if (isCurrent(epoch)) setError(cause instanceof Error ? cause.message : 'Recalculation could not be completed.');
    } finally {
      if (isCurrent(epoch)) setBusy('');
    }
  };

  const selectSnapshot = async (id: string): Promise<void> => {
    selectedSnapshotRef.current = id;
    setSelectedSnapshot(id);
    setRecalculated(null);
    setSnapshotDetail(null);
    const epoch = ++detailEpoch.current;
    setDetailBusy('Reading the selected snapshot rate rows…');
    setError('');
    try {
      const detail = await client.pricingSnapshot(id);
      if (detailEpoch.current === epoch && selectedSnapshotRef.current === id) setSnapshotDetail(detail);
    } catch (cause) {
      if (detailEpoch.current === epoch) setError(cause instanceof Error ? cause.message : 'Snapshot rate rows could not be read.');
    } finally {
      if (detailEpoch.current === epoch) setDetailBusy('');
    }
  };

  const loadMore = async (vendor: PricingVendor): Promise<void> => {
    const cursor = nextCursor[vendor];
    if (!cursor || busy) return;
    const epoch = begin(`Reading more ${vendor} snapshot headers…`);
    try {
      const page = await client.pricingSnapshots(vendor, cursor);
      if (!isCurrent(epoch)) return;
      setSnapshots((previous) => {
        return { ...previous, [vendor]: mergeSnapshotRows(previous[vendor] ?? [], page.snapshots) };
      });
      historyLoadedOnce.current[vendor] = true;
      setNextCursor((previous) => ({ ...previous, [vendor]: page.next_cursor ?? '' }));
      setHistoryReads((previous) => ({ ...previous, [vendor]: { state: 'loaded' } }));
    } catch (cause) {
      if (isCurrent(epoch)) {
        const message = cause instanceof Error ? cause.message : `${pricingVendorName(vendor)} snapshot history could not be read.`;
        setHistoryReads((previous) => ({ ...previous, [vendor]: { state: 'unavailable', message } }));
      }
    } finally {
      if (isCurrent(epoch)) setBusy('');
    }
  };

  const changeEstimateId = (id: string): void => {
    estimateIdRef.current = id;
    setEstimateId(id);
    estimateRef.current = null;
    setEstimate(null);
    setRecalculated(null);
    requestEpoch.current += 1;
    setBusy('');
  };

  const candidates = estimate
    ? snapshots[estimate.vendor_id as PricingVendor] ?? []
    : [];

  return (
    <section className="pricing" aria-labelledby="pricing-heading">
      <header>
        <div>
          <h2 id="pricing-heading">Published model pricing</h2>
          <p>
            Official published rates support API-equivalent and estimated-cost calculations. They do not report an invoice
            or subscription allowance. {refreshPolicyText(refreshPolicy)}
          </p>
        </div>
        <button type="button" onClick={() => void load()} disabled={busy !== ''}>Refresh status</button>
      </header>

      {error && <p className="pricing__error" role="alert"><CodedMessage text={error} /></p>}
      {busy && <p role="status">{busy}</p>}

      <div className="pricing__sources">
        {vendors.map((vendor) => (
          <PricingSourceCard
            key={vendor}
            vendor={vendor}
            status={status?.find((row) => row.vendor_id === vendor)}
            lastGoodSnapshotId={snapshots[vendor]?.[0]?.snapshot_id}
            busy={busy !== ''}
            onRefresh={(value) => void refresh(value)}
          />
        ))}
      </div>

      {vendors.map((vendor) => (
        <PricingSnapshotHistory
          key={vendor}
          vendor={vendor}
          snapshots={snapshots[vendor] ?? []}
          read={historyReads[vendor]}
          cursor={nextCursor[vendor] ?? ''}
          selectedSnapshot={selectedSnapshot}
          detail={snapshotDetail}
          detailBusy={detailBusy}
          busy={busy !== ''}
          onSelect={selectSnapshot}
          onLoadMore={loadMore}
        />
      ))}

      <section className="pricing__inspect">
        <h3>Inspect a retained estimate</h3>
        <label>
          Estimate ID
          <input value={estimateId} onChange={(event) => changeEstimateId(event.target.value)} />
        </label>
        {(() => { const reason = busy !== '' ? 'Waiting for the current request to finish.' : estimateId.trim() === '' ? 'Enter an estimate ID first.' : '';
          return <>
            <button type="button" onClick={() => void inspect()} disabled={reason !== ''} aria-describedby="pricing-inspect-reason" title={reason || undefined}>Inspect estimate</button>
            <p id="pricing-inspect-reason" className="pricing__reason">{reason}</p>
          </>; })()}
        {estimate && (
          <>
            <PricingEstimateCard estimate={estimate} title="Retained estimate" />
            <p>A recalculation creates a linked estimate and leaves the retained estimate unchanged.</p>
            <button
              type="button"
              onClick={() => void recalculate()}
              disabled={busy !== '' || !candidates.some((item) => item.snapshot_id === selectedSnapshot)}
            >
              Recalculate against selected snapshot
            </button>
            {recalculated && <PricingEstimateCard estimate={recalculated} title="New linked recalculation" />}
          </>
        )}
      </section>
    </section>
  );
}

function metadataOf(snapshot: PricingSnapshot): PricingSnapshotMetadata {
  const { rates: _rates, ...metadata } = snapshot;
  return metadata;
}
