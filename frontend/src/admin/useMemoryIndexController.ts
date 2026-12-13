import { subscribePushedRead } from '../bridge/stateTopic';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { PALACE_INDEX_PAGE_SIZE } from '../bridge/palaceConstants';
import type { PalaceArchive as PalaceIndexArchive, PalaceIndexAction, PalaceIndexControl, PalaceIndexEstimate, PalaceIndexMode, PalaceIndexRun, PalaceIndexStart, PalaceIndexStatus } from '../bridge/generated/palace.gen';
import type { MemoryBankController } from './useMemoryBankController';

export interface MemoryIndexController {
  readonly archive: PalaceIndexArchive;
  readonly mode: PalaceIndexMode;
  readonly setMode: (value: PalaceIndexMode) => void;
  readonly status: PalaceIndexStatus | null;
  readonly loading: boolean;
  readonly busy: boolean;
  readonly error: string | null;
  readonly notice: string | null;
  readonly stoppingPreparation: boolean;
  readonly preparationStopPending: PalaceIndexControl | null;
  readonly pending: PalaceIndexStart | PalaceIndexControl | null;
  readonly refresh: () => void;
  readonly loadIssues: (offset: number) => void;
  readonly start: () => void;
  /** Start asks for an estimate first; the run starts only on confirmStart. */
  readonly estimate: PalaceIndexEstimate | null;
  readonly estimating: boolean;
  readonly confirmStart: () => void;
  readonly cancelEstimate: () => void;
  readonly stop: () => void;
  readonly resume: () => void;
  readonly retry: () => void;
  readonly retryPreparationStop: () => void;
  readonly dismissPreparationStop: () => void;
  readonly crossTargetBusy: boolean;
}

const message = (cause: unknown, fallback: string): string => cause instanceof Error && cause.message ? cause.message : typeof cause === 'object' && cause !== null && 'message' in cause && typeof cause.message === 'string' ? cause.message : fallback;
const errorCode = (cause: unknown): string => typeof cause === 'object' && cause !== null && 'code' in cause && typeof cause.code === 'string' ? cause.code : '';
const commandID = (): string => { const value = globalThis.crypto?.randomUUID?.(); if (!value) throw new Error('Secure index command IDs are unavailable.'); return value; };
const isLive = (run: PalaceIndexRun | null): boolean => run !== null && ['queued', 'running', 'stopping'].includes(run.state);
export const isIndexPreparing = (run: PalaceIndexRun | null): boolean => run !== null && (run as PalaceIndexRun & { readonly preparing?: boolean }).preparing === true;
const isResumable = (run: PalaceIndexRun | null): boolean => run !== null && !isIndexPreparing(run) && ['stopped', 'interrupted', 'completed_errors'].includes(run.state);
const isDefinitive = (cause: unknown): boolean => {
  const code = errorCode(cause);
  if (code === 'ERR-CANCELLED' || code === 'ERR-ROUTE-UNAVAILABLE' || message(cause, '').includes('could not be persisted')) return false;
  return code.startsWith('ERR-');
};

export function useMemoryIndexController(client: HostClient | null, memory: MemoryBankController, enabled: boolean): MemoryIndexController {
  const [mode, setMode] = useState<PalaceIndexMode>('missing');
  const [status, setStatus] = useState<PalaceIndexStatus | null>(null);
  const [issueOffset, setIssueOffset] = useState(0);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [stoppingPreparation, setStoppingPreparation] = useState(false);
  const [preparationStopPending, setPreparationStopPending] = useState<PalaceIndexControl | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const [pending, setPending] = useState<PalaceIndexStart | PalaceIndexControl | null>(null);
  const [pollKick, setPollKick] = useState(0);
  const [estimate, setEstimate] = useState<PalaceIndexEstimate | null>(null);
  const [estimating, setEstimating] = useState(false);
  const estimateSequence = useRef(0);
  const mounted = useRef(true);
  const statusRef = useRef<PalaceIndexStatus | null>(null);
  const pendingRef = useRef<PalaceIndexStart | PalaceIndexControl | null>(null);
  const databaseRef = useRef(memory.database);
  const issueOffsetRef = useRef(0);
  const readSequence = useRef(0);
  const commandBusy = useRef(false);
  const preparationStopBusy = useRef(false);
  const preparationStopPendingRef = useRef<PalaceIndexControl | null>(null);
  const preparationStopTarget = useRef<{ database: string; runID: string } | null>(null);
  databaseRef.current = memory.database;
  issueOffsetRef.current = issueOffset;
  statusRef.current = status;

  useEffect(() => { mounted.current = true; return () => { mounted.current = false; readSequence.current += 1; }; }, []);
  useEffect(() => { estimateSequence.current += 1; setEstimate(null); setEstimating(false); }, [memory.database, memory.archive, mode]);
  useEffect(() => { readSequence.current += 1; statusRef.current = null; setStatus(null); setIssueOffset(0); issueOffsetRef.current = 0; setError(null); setNotice(null); setReadError(null); setLoading(false); }, [memory.database]);

  const read = useCallback(async (offset = issueOffsetRef.current): Promise<void> => {
    const database = databaseRef.current;
    if (!client || !enabled || !database) return;
    const sequence = ++readSequence.current;
    setLoading(true);
    try {
      let next = await client.palaceIndexStatus({ database, issue_offset: offset });
      if (offset > 0 && next.run && offset >= next.run.issue_total) {
        next = await client.palaceIndexStatus({ database, run_id: next.run.run_id, issue_offset: 0 });
        if (mounted.current && sequence === readSequence.current) { setIssueOffset(0); issueOffsetRef.current = 0; }
      }
      if (!mounted.current || sequence !== readSequence.current || databaseRef.current !== database) return;
      statusRef.current = next;
      setStatus(next);
      setReadError(null);
    } catch (cause) {
      if (mounted.current && sequence === readSequence.current) setReadError(message(cause, 'Index status could not be read; the last observed state is retained.'));
    } finally {
      if (mounted.current && sequence === readSequence.current) setLoading(false);
    }
  }, [client, enabled]);

  const refresh = useCallback(() => { void read(); }, [read]);
  const loadIssues = useCallback((offset: number) => {
    if (!Number.isSafeInteger(offset) || offset < 0 || offset % PALACE_INDEX_PAGE_SIZE !== 0) return;
    issueOffsetRef.current = offset;
    setIssueOffset(offset);
    void read(offset);
  }, [read]);

  useEffect(() => {
    if (!enabled || !client || !memory.database) return;
    // The status is read when shown and whenever the host saves an index run of this database.
    return subscribePushedRead(client, 'palace.index', async () => { await read(); }, { scope: memory.database, minGapMs: 500 });
  }, [client, enabled, memory.database, pollKick, read]);

  const applyFailure = useCallback((cause: unknown) => {
    if (isDefinitive(cause)) { pendingRef.current = null; setPending(null); }
    setError(message(cause, 'Index operation outcome was not confirmed. Retry with the same command.'));
  }, []);

  const execute = useCallback((payload: PalaceIndexStart | PalaceIndexControl, retrying = false) => {
    if (!client || !enabled || commandBusy.current || (pendingRef.current && (!retrying || pendingRef.current !== payload))) return;
    commandBusy.current = true;
    const targetDatabase = payload.database;
    pendingRef.current = payload;
    setPending(payload);
    setBusy(true);
    setError(null);
    readSequence.current += 1;
    const operation = Promise.resolve().then(() => 'action' in payload ? client.palaceIndexControl(payload) : client.palaceIndexStart(payload));
    void operation.then((next) => {
      if (!mounted.current) return;
      readSequence.current += 1;
      setLoading(false);
      pendingRef.current = null;
      setPending(null);
      if (databaseRef.current !== targetDatabase) { setError('The selected database changed before this command settled; refresh that database to inspect the retained run.'); return; }
      if (!('action' in payload) && preparationStopTarget.current?.runID === next.run_id && preparationStopTarget.current.database === targetDatabase) { void read(); return; }
      const observation = { database: next.database, run: next };
      statusRef.current = observation;
      setStatus(observation);
      issueOffsetRef.current = 0;
      setIssueOffset(0);
      setError(null);
      setPollKick((value) => value + 1);
    }).catch((cause) => {
      readSequence.current += 1;
      if (!mounted.current) return;
      setLoading(false);
      if (!('action' in payload) && preparationStopTarget.current?.database === targetDatabase) {
        pendingRef.current = null; setPending(null);
        setNotice('Index preparation ended. Refresh to confirm the current state.');
        void read();
      } else applyFailure(cause);
    }).finally(() => { commandBusy.current = false; if (mounted.current) setBusy(false); });
  }, [applyFailure, client, enabled, read]);

  const canStart = useCallback((): boolean => {
    const run = statusRef.current?.run ?? null;
    return !!client && enabled && !!memory.database && !memory.dirty && !pendingRef.current && !preparationStopPendingRef.current && !isLive(run);
  }, [client, enabled, memory.database, memory.dirty]);
  // Start reads the estimate for exactly the database, archive and mode it
  // would run; the run is sent only when that estimate is confirmed.
  const start = useCallback(() => {
    if (!client || !canStart()) return;
    const sequence = ++estimateSequence.current;
    const query = { database: memory.database, archive: memory.archive, mode };
    setEstimating(true); setEstimate(null); setError(null); setNotice(null);
    void client.palaceIndexEstimate(query)
      .then((next) => { if (mounted.current && sequence === estimateSequence.current) setEstimate(next); })
      .catch((cause) => { if (mounted.current && sequence === estimateSequence.current) setError(message(cause, 'The estimate could not be read. Nothing was started.')); })
      .finally(() => { if (mounted.current && sequence === estimateSequence.current) setEstimating(false); });
  }, [canStart, client, memory.archive, memory.database, mode]);
  const confirmStart = useCallback(() => {
    const confirmed = estimate;
    if (!confirmed || confirmed.database !== memory.database || confirmed.archive !== memory.archive || confirmed.mode !== mode || !canStart()) return;
    estimateSequence.current += 1;
    setEstimate(null);
    preparationStopTarget.current = null;
    execute({ command_id: commandID(), database: confirmed.database, archive: confirmed.archive, mode: confirmed.mode });
  }, [canStart, estimate, execute, memory.archive, memory.database, mode]);
  const cancelEstimate = useCallback(() => { estimateSequence.current += 1; setEstimate(null); setEstimating(false); }, []);
  const sendPreparationStop = useCallback((payload: PalaceIndexControl) => {
    if (!client || preparationStopBusy.current) return;
    preparationStopBusy.current = true;
    preparationStopPendingRef.current = payload; setPreparationStopPending(payload);
    preparationStopTarget.current = { database: payload.database, runID: payload.run_id ?? '' };
    setStoppingPreparation(true); setError(null); setNotice(null);
    void client.palaceIndexControl(payload)
      .then((next) => {
        preparationStopPendingRef.current = null;
        if (!mounted.current) return;
        setPreparationStopPending(null);
        if (databaseRef.current !== payload.database) return;
        statusRef.current = { database: payload.database, run: next }; setStatus(statusRef.current);
        setNotice('Stop requested. Waiting for preparation to finish.');
        setPollKick((value) => value + 1);
        void read();
      })
      .catch((cause) => { if (mounted.current && databaseRef.current === payload.database) setError(message(cause, 'Could not confirm that index preparation stopped. Refresh or retry the same Stop.')); })
      .finally(() => { preparationStopBusy.current = false; if (mounted.current) setStoppingPreparation(false); });
  }, [client, read]);
  const control = useCallback((action: PalaceIndexAction) => {
    const run = statusRef.current?.run ?? null;
    if (!client || !enabled || !run || run.database !== databaseRef.current) return;
    if (action === 'stop' && isIndexPreparing(run)) {
      if (preparationStopBusy.current || run.state === 'stopping') return;
      const prior = preparationStopPendingRef.current;
      if (prior && (prior.database !== run.database || prior.run_id !== run.run_id)) return;
      sendPreparationStop(prior ?? { command_id: commandID(), database: run.database, run_id: run.run_id, action: 'stop' });
      return;
    }
    if (pendingRef.current) return;
    if (action === 'stop' ? !isLive(run) : !isResumable(run)) return;
    execute({ command_id: commandID(), database: run.database, run_id: run.run_id, action });
  }, [client, enabled, execute, sendPreparationStop]);
  const retry = useCallback(() => { if (pendingRef.current) execute(pendingRef.current, true); }, [execute]);
  const retryPreparationStop = useCallback(() => { if (preparationStopPendingRef.current) sendPreparationStop(preparationStopPendingRef.current); }, [sendPreparationStop]);
  const dismissPreparationStop = useCallback(() => { if (preparationStopBusy.current) return; preparationStopPendingRef.current = null; setPreparationStopPending(null); setError(null); void read(); }, [read]);
  return { archive: memory.archive, mode, setMode, status, loading, busy, error: error ?? readError, notice, stoppingPreparation, preparationStopPending, pending, refresh, loadIssues, start, estimate, estimating, confirmStart, cancelEstimate, stop: () => control('stop'), resume: () => control('resume'), retry, retryPreparationStop, dismissPreparationStop, crossTargetBusy: busy || pending !== null || preparationStopPending !== null };
}
