import type { KeyboardEvent, ReactNode } from 'react';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';
import { restoreFocus } from '../primitives/modal/focus';

/** A key in a field that keeps Escape for itself (a reason box, a page number, a version picker) never closes the slot. */
const FIELD = 'input, textarea, select, [contenteditable="true"]';

/** Gives focus back after the slot's content closed: the control that opened it, else the Board's run view. */
export function returnFocusAfterClose(opener: HTMLElement | null): void {
  requestAnimationFrame(() => restoreFocus(opener, document.querySelector<HTMLElement>('[data-board-run-view]')));
}

/** Escape with focus inside the slot closes what the slot shows. With nothing closable, it is a plain box. */
export function SlotCloseScope({ onEscape, children }: { readonly onEscape?: () => void; readonly children: ReactNode }) {
  const keyDown = (event: KeyboardEvent<HTMLDivElement>): void => {
    if (onEscape === undefined || event.key !== 'Escape' || event.defaultPrevented || inputMethodOwnsKey(event, 'board_review_slot', 'board')) return;
    if (event.target instanceof Element && event.target.closest(FIELD) !== null) return;
    event.preventDefault(); event.stopPropagation(); onEscape();
  };
  return <div className="boardSlotScope" onKeyDown={keyDown}>{children}</div>;
}
