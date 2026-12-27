import { useCallback, useRef, useState, type MutableRefObject, type PointerEvent as ReactPointerEvent } from 'react';
import { beginPointerDrag, type DragPoint } from '../primitives/drag/pointerDrag';
import type { BoardPaneId } from './boardPanePlacement';
import type { BoardPlaceSource } from './boardPaneContext';
import type { BoardPaneReport } from './useBoardPaneState';

export interface BoardDropTarget { readonly pane: BoardPaneId; readonly rect: DOMRect; readonly container: HTMLElement }
export interface BoardPaneDrag {
  readonly conversationId: string;
  readonly title: string;
  readonly point: DragPoint;
  readonly over: BoardPaneId | null;
  readonly targets: readonly BoardDropTarget[];
}

/** The drag's position lives outside React state, so a move redraws only the drag layer and never the shell. */
export interface BoardPaneDragStore {
  readonly get: () => BoardPaneDrag | null;
  readonly subscribe: (listener: () => void) => () => void;
}

function createDragStore(): BoardPaneDragStore & { readonly set: (value: BoardPaneDrag | null) => void } {
  let value: BoardPaneDrag | null = null;
  const listeners = new Set<() => void>();
  return {
    get: () => value,
    set: (next) => { value = next; for (const listener of listeners) listener(); },
    subscribe: (listener) => { listeners.add(listener); return () => { listeners.delete(listener); }; },
  };
}

/** The panes that can take a drop, measured when the drag starts: a pane behind another stage tab measures empty. */
function measureTargets(elements: ReadonlyMap<BoardPaneId, HTMLElement>): BoardDropTarget[] {
  return [...elements].flatMap(([pane, element]) => {
    const container = element.parentElement;
    if (container === null) return [];
    const rect = container.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0 ? [{ pane, rect, container }] : [];
  });
}

/**
 * The pane under the point, only when the page there belongs to that pane:
 * a menu or dialog over it, or an embedded browser page (its own native
 * window, which the page reports as the element beneath it), is no target.
 */
function paneAt(targets: readonly BoardDropTarget[], point: DragPoint): BoardPaneId | null {
  if (targets.length === 0) return null;
  const hit = document.elementFromPoint(point.x, point.y);
  return targets.find(({ rect, container }) => point.x >= rect.left && point.x < rect.right && point.y >= rect.top && point.y < rect.bottom
    && hit !== null && container.contains(hit))?.pane ?? null;
}

export interface BoardPaneDragOptions {
  readonly enabled: boolean;
  readonly elements: MutableRefObject<Map<BoardPaneId, HTMLElement>>;
  readonly place: (pane: BoardPaneId, conversationId: string, source: BoardPlaceSource) => void;
  readonly titleOf: (conversationId: string) => string;
  readonly report: (report: BoardPaneReport) => void;
}

/** Dragging a chat tab: each Board pane in view is a drop target; dropping anywhere else does nothing. */
export function useBoardPaneDrag(options: BoardPaneDragOptions) {
  const optionsRef = useRef(options); optionsRef.current = options;
  const [store] = useState(createDragStore);
  const begin = useCallback((event: ReactPointerEvent<HTMLElement>, conversationId: string) => {
    if (!optionsRef.current.enabled) return;
    let targets: readonly BoardDropTarget[] = [];
    let title = '';
    beginPointerDrag(event, {
      onStart: (point) => {
        const { elements, titleOf, report } = optionsRef.current;
        title = titleOf(conversationId);
        // The drag exists from its start, so the Board can draw an empty review area before the panes are measured.
        store.set({ conversationId, title, point, over: null, targets: [] });
        targets = measureTargets(elements.current);
        report({ level: 'debug', event: 'board.pane.drag', conversationId, fields: { decision: 'started', targets: targets.map((target) => target.pane).join(',') || 'none' } });
      },
      // Measured again on a move: the review area may have been drawn since the drag began.
      onMove: (point) => { targets = measureTargets(optionsRef.current.elements.current); store.set({ conversationId, title, point, over: paneAt(targets, point), targets }); },
      onDrop: (point) => {
        const over = paneAt(targets, point);
        store.set(null);
        if (over !== null) { optionsRef.current.place(over, conversationId, 'drag'); return; }
        optionsRef.current.report({ level: 'debug', event: 'board.pane.drag', conversationId, cause: targets.length === 0 ? 'no_pane_in_view' : 'outside_panes',
          fields: { decision: 'dropped_nowhere' } });
      },
      onCancel: (cause) => {
        store.set(null);
        optionsRef.current.report({ level: 'debug', event: 'board.pane.drag', conversationId, cause, fields: { decision: 'cancelled' } });
      },
    });
  }, [store]);
  return { store: store as BoardPaneDragStore, begin };
}
