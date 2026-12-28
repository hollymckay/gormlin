import { useLayoutEffect, useRef, useState } from 'react';
import type { ConversationHistoryWindow } from './conversationHistory';

export interface OlderTranscriptHistory {
  readonly hasOlder: boolean;
  readonly loading: boolean;
  readonly failure: ConversationHistoryWindow['olderFailure'];
  readonly prependCount: number;
  readonly load: (signal: AbortSignal) => Promise<void>;
  readonly refresh: () => Promise<void>;
  /** While a transcript stands scrolled up, the older turns it holds stay. */
  readonly watchReader: (scrolledUp: () => boolean) => () => void;
}

export function olderTranscriptHistory(history: ConversationHistoryWindow | null,
  load: OlderTranscriptHistory['load'], refresh: OlderTranscriptHistory['refresh'], watchReader: OlderTranscriptHistory['watchReader']): OlderTranscriptHistory | undefined {
  return history === null ? undefined : { hasOlder: history.olderCursor !== undefined, loading: history.loadingOlder,
    failure: history.olderFailure, prependCount: history.prependCount, load, refresh, watchReader };
}

interface Anchor { readonly id: string; readonly offset: number }

export function visibleAnchor(viewport: HTMLElement): Anchor | null {
  const top = viewport.getBoundingClientRect().top;
  const rows = viewport.querySelectorAll<HTMLElement>('[data-transcript-row-id]');
  // Articles follow transcript order. Locate the first row whose bottom is
  // below the viewport top without measuring every article during a scroll.
  let lo = 0; let hi = rows.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (rows[mid].getBoundingClientRect().bottom <= top) lo = mid + 1;
    else hi = mid;
  }
  const row = rows[lo];
  return row ? { id: row.dataset.transcriptRowId!, offset: row.getBoundingClientRect().top - top } : null;
}

export function useTranscriptHistory(history: OlderTranscriptHistory | undefined) {
  const request = useRef<AbortController | null>(null);
  const anchor = useRef<Anchor | null>(null);
  const prepends = useRef(history?.prependCount ?? 0);
  const [refreshStatus, setRefreshStatus] = useState<'idle' | 'loading' | 'failed'>('idle');
  useLayoutEffect(() => () => { request.current?.abort(); }, []);

  function load(viewport: HTMLElement, manual: boolean): boolean {
    if (!history?.hasOlder || history.loading || request.current !== null ||
        (!manual && (history.failure !== null || viewport.scrollTop > 120))) return false;
    const controller = new AbortController();
    request.current = controller;
    anchor.current = visibleAnchor(viewport);
    const refreshing = history.failure === 'refresh';
    setRefreshStatus(refreshing ? 'loading' : 'idle');
    const read = refreshing ? history.refresh().then(
      () => { if (!controller.signal.aborted) setRefreshStatus('idle'); },
      () => { if (!controller.signal.aborted) setRefreshStatus('failed'); },
    ) : history.load(controller.signal);
    void read.finally(() => {
      if (request.current === controller) request.current = null;
    });
    return true;
  }

  function remember(viewport: HTMLElement): void {
    if (request.current !== null) anchor.current = visibleAnchor(viewport);
  }

  function restore(viewport: HTMLElement, keepPosition: boolean): boolean {
    const next = history?.prependCount ?? 0;
    const changed = next > prepends.current;
    prepends.current = next;
    if (!changed) return false;
    const before = anchor.current;
    anchor.current = null;
    if (keepPosition && before) {
      const row = viewport.querySelector<HTMLElement>(`[data-transcript-row-id="${CSS.escape(before.id)}"]`);
      if (row) viewport.scrollTop += row.getBoundingClientRect().top - viewport.getBoundingClientRect().top - before.offset;
    }
    return true;
  }

  const label = refreshStatus === 'loading' ? 'Refreshing saved history…'
    : history?.loading ? 'Loading older messages…'
      : history?.failure === 'refresh' ? (refreshStatus === 'failed' ? 'Retry refreshing saved history' : 'Refresh saved history')
        : history?.failure === 'retry' ? 'Retry loading older messages' : 'Load older messages';
  return { load, remember, restore, label, loading: history?.loading || refreshStatus === 'loading' };
}

export function OlderHistoryControl({ label, loading, onLoad }: {
  readonly label: string;
  readonly loading: boolean;
  readonly onLoad: () => void;
}) {
  return <div className="transcriptViewport__history">
    <button type="button" className="target-size" aria-disabled={loading} aria-live="polite" onClick={onLoad}>{label}</button>
  </div>;
}
