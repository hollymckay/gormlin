import { useRef, useState, useSyncExternalStore, type ReactNode, type PointerEvent, type KeyboardEvent } from 'react';
import './board-review.css';
import { readShellLayout, saveShellLayout } from '../shell/shellLayoutPreferences';
import { BoardPaneSlot } from '../control-plane/BoardPaneSlot';
import { useArtifactSurface } from '../artifacts/artifactSurface';
import { useBoardPaneContext } from '../shell/boardPaneContext';

const noSubscribe = (): (() => void) => () => {};
export type ReviewLayout = 'single' | 'stacked' | 'side';
const labels = { single: 'Board only', stacked: 'Board over diff', side: 'Board beside diff' } as const;
export function ReviewLayoutControl({ layout, onChange }: { readonly layout: ReviewLayout; readonly onChange: (layout: ReviewLayout) => void }) {
  return <div className="reviewLayoutControl" role="group" aria-label="Board and review layout">{(['single', 'stacked', 'side'] as const).map((value) => <button key={value} type="button" aria-label={labels[value]} title={labels[value]} aria-pressed={layout === value} onClick={() => onChange(value)}>
    <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true"><rect x="2.4" y="2.4" width="11.2" height="11.2" rx="1.6" />{value === 'stacked' ? <path d="M2.4 8h11.2" /> : value === 'side' ? <path d="M8 2.4v11.2" /> : null}</svg>
  </button>)}</div>;
}

/**
 * `reviewWanted` false means no change is pending or shown. The review area is then drawn only for an artifact the operator
 * (or an auto-open) selected, or a conversation placed in the review pane; otherwise the Board takes the room. The slot stays
 * mounted, hidden, so an artifact created meanwhile still opens in it. Omitted (fixtures, tests): the area is always drawn.
 */
export function BoardReviewLayout({ layout, board, review, reviewWanted }: { readonly layout: ReviewLayout; readonly board: ReactNode; readonly review: ReactNode; readonly reviewWanted?: boolean }) {
  const splitterSize = 8;
  const panes = useBoardPaneContext();
  const hasSelection = (useArtifactSurface()?.selection ?? null) !== null;
  const placed = panes?.enabled === true && panes.placements.review !== undefined;
  const dragging = useSyncExternalStore(panes?.drag.subscribe ?? noSubscribe, () => panes?.enabled === true && panes.drag.get() !== null, () => false);
  const shown = layout !== 'single' && (reviewWanted !== false || hasSelection || placed || dragging);
  const root = useRef<HTMLDivElement>(null);
  const [initialLayout] = useState(readShellLayout);
  const [stack, setStack] = useState(initialLayout.reviewStack), [side, setSide] = useState(initialLayout.reviewSide);
  const horizontal = layout === 'side', value = horizontal ? side : stack;
  const update = (value: number) => {
    const next = Math.min(80, Math.max(20, value));
    (horizontal ? setSide : setStack)(next);
    const saved = readShellLayout();
    saveShellLayout(horizontal ? { ...saved, reviewSide: next } : { ...saved, reviewStack: next });
  };
  const move = (event: PointerEvent<HTMLDivElement>) => {
    if (!event.currentTarget.hasPointerCapture(event.pointerId)) return;
    const rect = root.current?.getBoundingClientRect(); if (!rect) return;
    const extent = horizontal ? rect.width : rect.height;
    const pointer = horizontal ? event.clientX - rect.left : event.clientY - rect.top;
    const available = Math.max(1, extent - splitterSize);
    update((horizontal ? pointer / available : (pointer + splitterSize) / extent) * 100);
  };
  const keyboard = (event: KeyboardEvent<HTMLDivElement>) => {
    const delta = horizontal ? event.key === 'ArrowLeft' ? -2 : event.key === 'ArrowRight' ? 2 : 0 : event.key === 'ArrowUp' ? -2 : event.key === 'ArrowDown' ? 2 : 0;
    if (!delta && event.key !== 'Home' && event.key !== 'End') return;
    event.preventDefault(); update(event.key === 'Home' ? 20 : event.key === 'End' ? 80 : value + delta);
  };
  return <div ref={root} className={`boardReviewLayout boardReviewLayout--${layout}`}>
    <div className="boardReviewLayout__board" style={!shown ? undefined : { flex: horizontal ? `0 0 calc((100% - ${splitterSize}px) * ${value / 100})` : `0 0 calc(${value}% - ${splitterSize}px)` }}><BoardPaneSlot pane="board">{board}</BoardPaneSlot></div>
    {layout !== 'single' && <>{shown && <div className="boardReviewLayout__splitter" role="separator" tabIndex={0} aria-label="Resize Board and review" aria-orientation={horizontal ? 'vertical' : 'horizontal'} aria-valuemin={20} aria-valuemax={80} aria-valuenow={Math.round(value)} onKeyDown={keyboard}
      onPointerDown={(event) => { event.currentTarget.setPointerCapture(event.pointerId); event.currentTarget.focus(); }} onPointerMove={move} onPointerUp={(event) => { if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId); }}>
      <span aria-hidden="true">{Array.from({ length: 5 }, (_, index) => <i key={index} />)}</span>
    </div>}<div className="boardReviewLayout__review" style={shown ? undefined : { display: 'none' }}><BoardPaneSlot pane="review">{review}</BoardPaneSlot></div></>}
  </div>;
}
