/**
 * Sent-message history for the chat box: Up recalls older messages, Down newer ones, like a shell.
 *
 * Rules, all of them:
 * - A sent message is appended unless it is blank or equal to the newest entry. Only the newest `limit` are kept.
 * - Up starts browsing only when the box is empty. While browsing, Up and Down work only while the box still shows
 *   the recalled entry unedited, so a draft or an edited recall is never replaced by a key press.
 * - Up and Down are history's only with the caret on the first or last line; elsewhere they move the caret, so a
 *   multi-line recall can be walked before stepping on.
 * - Down past the newest entry leaves browsing and empties the box.
 * The list is stored in localStorage under one key, shared by every chat. If the store refuses a write (quota), the
 * oldest half is dropped until it fits.
 */

export const COMPOSER_HISTORY_KEY = 'gormlin.composer.history.v1';
export const DEFAULT_COMPOSER_HISTORY_ENTRIES = 1024;

export interface HistoryStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

/** The entries in `raw`, oldest first. Anything that is not a JSON array of strings reads as empty. */
export function parseHistory(raw: string | null): string[] {
  if (raw === null) return [];
  try {
    const value: unknown = JSON.parse(raw);
    return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value as string[] : [];
  } catch {
    return [];
  }
}

/** `entries` with `text` appended, trimmed to the newest `limit`. Blank text and a repeat of the newest entry append nothing. */
export function appendHistory(entries: readonly string[], text: string, limit: number): string[] {
  const keep = Math.max(1, Math.floor(limit));
  const next = text.trim() === '' || entries[entries.length - 1] === text ? [...entries] : [...entries, text];
  return next.length > keep ? next.slice(next.length - keep) : next;
}

/** Saves `entries`, dropping the oldest half while the store refuses. Returns what was saved. */
export function saveHistory(storage: HistoryStorage, entries: readonly string[]): readonly string[] {
  let kept = entries;
  for (;;) {
    try {
      storage.setItem(COMPOSER_HISTORY_KEY, JSON.stringify(kept));
      return kept;
    } catch {
      if (kept.length === 0) return kept;
      kept = kept.slice(Math.ceil(kept.length / 2));
    }
  }
}

/** Where a browse stands: the entries seen when it began and the index shown. */
export interface HistoryBrowse {
  readonly entries: readonly string[];
  readonly index: number;
}

/**
 * The next state for an Up (-1) or Down (+1) press with `draft` in the box, or null when the key is not history's
 * (the caret moves as usual). `show` is the text for the box; `browse` is null once browsing ends.
 */
export function stepHistory(browse: HistoryBrowse | null, draft: string, direction: -1 | 1, load: () => readonly string[]): { readonly browse: HistoryBrowse | null; readonly show: string } | null {
  if (browse === null) {
    if (direction === 1 || draft !== '') return null;
    const entries = load();
    if (entries.length === 0) return null;
    const index = entries.length - 1;
    return { browse: { entries, index }, show: entries[index]! };
  }
  if (draft !== browse.entries[browse.index]) return null;
  const index = browse.index + direction;
  if (index < 0) return { browse, show: draft };
  if (index >= browse.entries.length) return { browse: null, show: '' };
  return { browse: { entries: browse.entries, index }, show: browse.entries[index]! };
}

function browserStorage(): HistoryStorage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

/** The saved entries, oldest first, read fresh so every chat window sees the others' sends. */
export function loadComposerHistory(): readonly string[] {
  return parseHistory(browserStorage()?.getItem(COMPOSER_HISTORY_KEY) ?? null);
}

/** Records one sent message, keeping the newest `limit`. */
export function recordComposerHistory(text: string, limit: number): void {
  const storage = browserStorage();
  if (storage === null) return;
  saveHistory(storage, appendHistory(loadComposerHistory(), text, limit));
}

/** Whether a textarea's caret is on its first (up) or last (down) line, counting newlines only: a soft-wrapped line counts as one. */
export function textareaAtEdge(el: { readonly value: string; readonly selectionStart: number; readonly selectionEnd: number }, direction: 'up' | 'down'): boolean {
  if (el.selectionStart !== el.selectionEnd) return false;
  return direction === 'up' ? el.value.lastIndexOf('\n', el.selectionStart - 1) === -1 : el.value.indexOf('\n', el.selectionEnd) === -1;
}
