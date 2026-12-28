import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { TRANSCRIPT_RESTORE_EVENT, writeTranscriptScrollTop, type TranscriptRestoreRequest } from './transcriptPosition';

const ESTIMATED_ROW_PX = 120;
const ROW_GAP_PX = 18;
const OVERSCAN_PX = 900;

interface TranscriptItem { readonly id?: string }
interface Anchor { readonly id: string; readonly offset: number }
interface PendingCorrection { readonly anchor: Anchor; readonly follow: boolean }

/** Renders measured rows close to the transcript viewport. */
export function TranscriptWindow<T extends TranscriptItem>({ items, renderItem }: {
  readonly items: readonly T[];
  readonly renderItem: (item: T) => ReactNode;
}) {
  const scrollerRef = useRef<HTMLElement | null>(null);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const anchorRef = useRef<Anchor | null>(null);
  // A restored anchor wins over the scroll-derived one until its row has a measured height.
  const restoreRef = useRef<Anchor | null>(null);
  const pendingCorrection = useRef<PendingCorrection | null>(null);
  const heightsRef = useRef(new Map<string, number>());
  const [scroll, setScroll] = useState({ top: 0, height: 600 });
  const [measureRevision, setMeasureRevision] = useState(0);
  const [focusMessageId, setFocusMessageId] = useState<string | null>(null);
  const offsets = useMemo(() => {
    const values: number[] = [0];
    for (const item of items) {
      const height = heightsRef.current.get(item.id ?? '') ?? ESTIMATED_ROW_PX;
      values.push(values[values.length - 1] + height + ROW_GAP_PX);
    }
    return values;
  }, [items, measureRevision]);
  const total = Math.max(0, offsets[items.length] - (items.length ? ROW_GAP_PX : 0));
  const first = Math.max(0, offsets.findIndex((top, index) => index < items.length &&
    top + (heightsRef.current.get(items[index].id ?? '') ?? ESTIMATED_ROW_PX) >= scroll.top - OVERSCAN_PX));
  let last = first;
  while (last < items.length && offsets[last] < scroll.top + scroll.height + OVERSCAN_PX) last += 1;

  // Rows inserted above the anchor (an older-history page) move it by their estimated height, and the last page takes the
  // button above the rows away. Shift by the anchor's own change, by id, before anything recomputes the anchor from the old
  // scrollTop. rootAt is where the rows begin inside the scroller.
  const committedRef = useRef<{ items: readonly T[]; offsets: number[] } | null>(null);
  const rootAtRef = useRef(0);
  useLayoutEffect(() => {
    const before = committedRef.current;
    committedRef.current = { items, offsets };
    const anchor = anchorRef.current;
    // scrollerRef is cleared by the scroll-subscription cleanup that runs before this effect.
    const scroller = rootRef.current?.closest<HTMLElement>('.transcriptViewport__scroller');
    if (!before || before.items === items || !anchor || !scroller) return;
    const was = before.items.findIndex((item) => item.id === anchor.id);
    const now = items.findIndex((item) => item.id === anchor.id);
    if (was < 0 || now < 0) return;
    const rootAt = rootRef.current!.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop;
    const shift = rootAt + offsets[now] - rootAtRef.current - before.offsets[was];
    if (Math.abs(shift) < 1) return;
    writeTranscriptScrollTop(scroller, scroller.scrollTop + shift);
    reportActiveUIEvent({ level: 'debug', event: 'transcript.window.anchor_shifted', surface: 'chat', fields: {
      anchor_id: anchor.id, offset_before: before.offsets[was], offset_after: offsets[now], scroll_top: Math.round(scroller.scrollTop) } });
  }, [items, offsets]);

  const onScroll = useCallback(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const top = scroller.getBoundingClientRect().top;
    const rootTop = rootRef.current?.getBoundingClientRect().top ?? top;
    rootAtRef.current = rootTop - top + scroller.scrollTop;
    let lo = 0; let hi = items.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      const height = heightsRef.current.get(items[mid].id ?? '') ?? ESTIMATED_ROW_PX;
      if (rootTop + offsets[mid] + height <= top) lo = mid + 1;
      else hi = mid;
    }
    // A row of unknown height is no anchor: the text below it moves when it is measured.
    while (lo < items.length && !heightsRef.current.has(items[lo].id ?? '')) lo += 1;
    if (items[lo]?.id) anchorRef.current = { id: items[lo].id!, offset: rootTop + offsets[lo] - top };
    setScroll({ top: scroller.scrollTop, height: scroller.clientHeight || 600 });
  }, [items, offsets]);

  useLayoutEffect(() => {
    const measure = rootRef.current?.parentElement;
    const scroller = measure?.closest<HTMLElement>('.transcriptViewport__scroller') ?? measure?.parentElement;
    if (!scroller) return;
    scrollerRef.current = scroller;
    scroller.addEventListener('scroll', onScroll, { passive: true });
    onScroll();
    return () => { scroller.removeEventListener('scroll', onScroll); scrollerRef.current = null; };
  }, [onScroll]);

  useLayoutEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const viewportTop = scroller.getBoundingClientRect().top;
    const row = [...scroller.querySelectorAll<HTMLElement>('[data-transcript-row-id]')]
      .find((candidate) => heightsRef.current.has(candidate.dataset.transcriptRowId!) && candidate.getBoundingClientRect().bottom > viewportTop);
    if (row) anchorRef.current = { id: row.dataset.transcriptRowId!, offset: row.getBoundingClientRect().top - viewportTop };
  }, [scroll]);

  useLayoutEffect(() => {
    const root = rootRef.current;
    if (!root) return;
    const restore = (event: Event) => {
      const request = (event as CustomEvent<TranscriptRestoreRequest>).detail;
      const index = items.findIndex((item) => item.id === request.id);
      const scroller = scrollerRef.current;
      if (index < 0 || !scroller) return;
      const rowTop = root.getBoundingClientRect().top + offsets[index] - scroller.getBoundingClientRect().top;
      writeTranscriptScrollTop(scroller, scroller.scrollTop + rowTop - request.offset);
      restoreRef.current = anchorRef.current = { id: request.id, offset: request.offset };
      request.restored = true;
      setScroll({ top: scroller.scrollTop, height: scroller.clientHeight || 600 });
    };
    root.addEventListener(TRANSCRIPT_RESTORE_EVENT, restore);
    return () => root.removeEventListener(TRANSCRIPT_RESTORE_EVENT, restore);
  }, [items, offsets]);

  useEffect(() => {
    const root = rootRef.current;
    if (!root) return;
    const reveal = (event: Event) => {
      const id = (event as CustomEvent<string>).detail;
      const index = items.findIndex((item) => item.id === id);
      const scroller = scrollerRef.current;
      if (index < 0 || !scroller) return;
      scroller.scrollTop = offsets[index];
      setScroll({ top: scroller.scrollTop, height: scroller.clientHeight || 600 });
      setFocusMessageId(id);
    };
    root.addEventListener('gormlin-transcript-reveal', reveal);
    return () => root.removeEventListener('gormlin-transcript-reveal', reveal);
  }, [items, offsets]);

  useLayoutEffect(() => {
    const pending = restoreRef.current ? { anchor: restoreRef.current, follow: false } : pendingCorrection.current;
    const scroller = scrollerRef.current;
    if (pending && scroller) {
      if (pending.follow) writeTranscriptScrollTop(scroller, Math.max(0, scroller.scrollHeight - scroller.clientHeight));
      else {
        const row = [...scroller.querySelectorAll<HTMLElement>('[data-transcript-row-id]')]
          .find((candidate) => candidate.dataset.transcriptRowId === pending.anchor.id);
        if (row) writeTranscriptScrollTop(scroller, scroller.scrollTop + row.getBoundingClientRect().top - scroller.getBoundingClientRect().top - pending.anchor.offset);
        const restoring = restoreRef.current;
        if (row && restoring?.id === pending.anchor.id && heightsRef.current.has(restoring.id)) {
          restoreRef.current = null;
          reportActiveUIEvent({ level: 'debug', event: 'transcript.position.anchor_settled', surface: 'chat', fields: { anchor_id: restoring.id,
            target_offset: restoring.offset, actual_offset: Math.round(row.getBoundingClientRect().top - scroller.getBoundingClientRect().top), scroll_top: Math.round(scroller.scrollTop) } });
        }
      }
      pendingCorrection.current = null;
      onScroll();
    }
  }, [measureRevision, onScroll]);

  useLayoutEffect(() => {
    if (!focusMessageId) return;
    const target = [...(rootRef.current?.querySelectorAll<HTMLElement>('[data-transcript-row-id]') ?? [])]
      .find((row) => row.dataset.transcriptRowId === focusMessageId);
    if (target) { target.focus(); setFocusMessageId(null); }
  }, [focusMessageId, first, last, measureRevision]);

  /** The rows are placed anew with their measured heights, and the reader keeps their place. */
  const placeAnew = useCallback(() => {
    const scroller = scrollerRef.current;
    if (anchorRef.current && scroller) {
      pendingCorrection.current = { anchor: anchorRef.current, follow: scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= 24 };
    }
    setMeasureRevision((revision) => revision + 1);
  }, []);
  // A row just drawn stands at an estimated height. It is measured before the screen shows it: the observer below comes a
  // frame later, and until then the estimate was seen as a gap. On the first drawing the viewport has not chosen a place yet.
  useLayoutEffect(() => {
    const heights = heightsRef.current;
    const drawn = heights.size > 0;
    let changed = false;
    rootRef.current?.querySelectorAll<HTMLElement>('[data-transcript-window-row-id]').forEach((row) => {
      const id = row.dataset.transcriptWindowRowId;
      if (!id || heights.has(id)) return; // known: asking for its height would force a layout with every piece of a reply
      const height = row.getBoundingClientRect().height;
      if (height === 0) return;
      heights.set(id, height);
      changed = true;
    });
    if (!changed) return;
    if (drawn) placeAnew(); else setMeasureRevision((revision) => revision + 1);
  }, [first, last, items, measureRevision, placeAnew]);

  useEffect(() => {
    const root = rootRef.current;
    if (!root || typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver((entries) => {
      let changed = false;
      for (const entry of entries) {
        const id = (entry.target as HTMLElement).dataset.transcriptWindowRowId;
        const height = entry.contentRect.height;
        if (!id || heightsRef.current.get(id) === height) continue;
        heightsRef.current.set(id, height);
        changed = true;
      }
      if (changed) placeAnew();
    });
    root.querySelectorAll<HTMLElement>('[data-transcript-window-row-id]').forEach((row) => observer.observe(row));
    return () => observer.disconnect();
  }, [first, last, items, measureRevision, placeAnew]);

  const mounted = new Set<number>();
  if (typeof document === 'undefined') {
    for (let index = 0; index < items.length; index += 1) mounted.add(index);
  } else for (let index = first; index < last; index += 1) mounted.add(index);
  const pinned = [restoreRef.current?.id, anchorRef.current?.id, typeof document === 'undefined' ? null
    : document.activeElement?.closest<HTMLElement>('[data-transcript-row-id]')?.dataset.transcriptRowId];
  for (const id of pinned) {
    const index = items.findIndex((item) => item.id === id);
    if (index >= 0) mounted.add(index);
  }
  const rendered: ReactNode[] = [];
  for (const index of [...mounted].sort((a, b) => a - b)) {
    const item = items[index];
    rendered.push(<div key={item.id ?? index} data-transcript-window-row-id={item.id}
      className="gormlinTranscript__windowRow" style={{ top: offsets[index], left: 0, right: 0 }}>
      {renderItem(item)}
    </div>);
  }
  useEffect(() => {
    reportActiveUIEvent({ level: 'debug', event: 'transcript.window.changed', surface: 'chat',
      fields: { first_row_id: items[first]?.id ?? '', last_row_id: items[Math.max(first, last - 1)]?.id ?? '',
        total_rows: items.length, mounted_rows: mounted.size } });
  }, [first, last, items.length, items[first]?.id, items[Math.max(first, last - 1)]?.id, mounted.size]);
  return <div ref={rootRef} className="gormlinTranscript__window" style={{ height: total }}>{rendered}</div>;
}
