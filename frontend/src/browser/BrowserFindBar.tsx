import { useEffect, useRef, useState, type ReactElement } from 'react';
import type { BrowserControlAction, BrowserControlOptions } from './browserSchemas';
import type { BrowserFind } from './browserClient';
import { inputMethodOwnsKey } from '../primitives/keyboard/inputMethodKey';
import './BrowserPanels.css';

export interface BrowserFindBarProps {
  readonly find: BrowserFind | null;
  /** What the last search in any tab was for: a bar opened anew holds it, selected, as Chrome's does. */
  readonly lastQuery: string;
  /** Bumps each time Ctrl+F asks for the bar, so a repeat press refocuses it. */
  readonly focusRequest: number;
  readonly disabled: boolean;
  readonly onAction: (action: BrowserControlAction, url?: string, options?: BrowserControlOptions) => void;
  readonly onQuery: (query: string) => void;
  readonly onClose: () => void;
}

/** Find in page: Enter and Shift+Enter step through matches, Esc closes. */
export function BrowserFindBar({ find, lastQuery, focusRequest, disabled, onAction, onQuery, onClose }: BrowserFindBarProps): ReactElement {
  const [query, setQuery] = useState(find?.query ?? lastQuery);
  const inputRef = useRef<HTMLInputElement>(null);
  // While a tab is being switched to, its controls are off for a moment, and a field that is off takes no focus.
  useEffect(() => { if (disabled) return; window.focus(); inputRef.current?.focus(); inputRef.current?.select(); }, [focusRequest, disabled]);
  // Opened with the last text, the bar counts and marks it but leaves the page where it is.
  useEffect(() => { if (find === null && query !== '') onAction('find', undefined, { query, forward: true, find_next: false }); }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const search = (text: string): void => { onQuery(text); onAction('find', undefined, { query: text, forward: true, find_next: true }); };
  const step = (forward: boolean): void => { if (query !== '') onAction('find', undefined, { query, forward, find_next: true }); };
  const summary = query === '' ? '' : find === null || find.query !== query || (find.count === 0 && !find.done) ? '' : find.count === 0 ? 'No matches' : `${find.active} of ${find.count}`;
  return <div className="browser-find" role="search" aria-label="Find in page" data-browser-overlay="find" data-browser-overlay-rect="find"
    onMouseDown={(event) => { if (event.target !== inputRef.current) event.preventDefault(); }}>{/* a click on a button leaves the keyboard in the field */}
    <input ref={inputRef} value={query} placeholder="Find in page" spellCheck={false} disabled={disabled} aria-label="Find in page"
      onChange={(event) => { setQuery(event.target.value); search(event.target.value); }}
      onKeyDown={(event) => {
        if (inputMethodOwnsKey(event, 'find_bar', 'browser')) return; // the input method's Enter or Esc neither steps nor closes
        if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); onClose(); return; }
        if (event.key === 'Enter') { event.preventDefault(); step(!event.shiftKey); }
      }} />
    <span className="browser-find__count" role="status" aria-live="polite">{summary}</span>
    <button type="button" aria-label="Previous match" disabled={disabled || query === ''} onClick={() => step(false)}>Prev</button>
    <button type="button" aria-label="Next match" disabled={disabled || query === ''} onClick={() => step(true)}>Next</button>
    <button type="button" aria-label="Close find" onClick={onClose}>Close</button>
  </div>;
}

export default BrowserFindBar;
