import { createContext, useContext, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react';
import type { BoardPaneId, BoardPanePlacements } from './boardPanePlacement';
import type { BoardPaneDragStore } from './useBoardPaneDrag';

export type BoardPlaceSource = 'drag' | 'menu';
export type BoardGiveBackSource = 'header' | 'menu' | 'navigation';

/**
 * What the shell lends the Board's panes and the chat tab strip so a
 * conversation can be shown in a pane. Absent outside the shell (fixtures,
 * tests): a pane then shows only its own content.
 */
export interface BoardPaneContextValue {
  /** False in the narrow shell, where Chat is itself a stage tab: panes show their own content and nothing is offered. */
  readonly enabled: boolean;
  readonly placements: BoardPanePlacements;
  /** The panes the Board has now, in order (the review pane only while the layout is stacked or side by side). */
  readonly panes: readonly BoardPaneId[];
  readonly register: (pane: BoardPaneId, element: HTMLElement) => () => void;
  /** The chat tab drag in progress (null at rest); the Board draws its empty review area while one is under way. */
  readonly drag: BoardPaneDragStore;
  readonly place: (pane: BoardPaneId, conversationId: string, source: BoardPlaceSource) => void;
  readonly giveBack: (pane: BoardPaneId, source: BoardGiveBackSource) => void;
  readonly beginTabDrag: (event: ReactPointerEvent<HTMLElement>, conversationId: string) => void;
  /** The conversation as a pane shows it; `giveBack` is the pane header's one control. */
  readonly renderConversation: (conversationId: string, giveBack: () => void) => ReactNode;
}

export const BoardPaneContext = createContext<BoardPaneContextValue | null>(null);

export function useBoardPaneContext(): BoardPaneContextValue | null {
  return useContext(BoardPaneContext);
}

type OwnContentListener = (pane: BoardPaneId) => void;
const ownContentListeners = new Set<OwnContentListener>();

/**
 * Asks a Board pane to show its own content because the operator was just
 * sent to something inside it (a hold to rule on, a change to review). A
 * conversation placed there would otherwise cover what they were sent to.
 */
export function showBoardPaneOwnContent(pane: BoardPaneId): void {
  ownContentListeners.forEach((listener) => listener(pane));
}

/** The shell's pane state listens here; the returned function stops listening. */
export function onBoardPaneOwnContentWanted(listener: OwnContentListener): () => void {
  ownContentListeners.add(listener);
  return () => { ownContentListeners.delete(listener); };
}
