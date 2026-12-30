import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { visibleAnchor } from './TranscriptOlderHistory';

/** Where a conversation's transcript was left: following the latest, or a message id and its offset from the viewport top. */
export type TranscriptPosition = { readonly mode: 'follow' } | { readonly mode: 'anchor'; readonly id: string; readonly offset: number };
export interface TranscriptRestoreRequest { readonly id: string; readonly offset: number; restored: boolean }

export const TRANSCRIPT_RESTORE_EVENT = 'gormlin-transcript-restore';
const LIMIT = 200;
// Session memory, one entry per conversation. The viewport is keyed by conversation and remounts on every switch.
const positions = new Map<string, TranscriptPosition>();
// The last scrollTop the transcript window itself wrote, so the viewport can tell a row-measurement
// correction from a user scroll instead of reading it as "the user scrolled away from the latest".
const windowWrites = new WeakMap<HTMLElement, number>();

export function writeTranscriptScrollTop(scroller: HTMLElement, top: number): void {
  scroller.scrollTop = top;
  windowWrites.set(scroller, scroller.scrollTop);
}

/** True when the scroller sits where the transcript window last put it; the record is consumed either way. */
export function takeTranscriptWindowWrite(scroller: HTMLElement): boolean {
  const top = windowWrites.get(scroller);
  windowWrites.delete(scroller);
  return top !== undefined && Math.abs(scroller.scrollTop - top) < 1;
}

function where(viewport: HTMLElement) {
  return { scroll_top: Math.round(viewport.scrollTop), distance_from_bottom: Math.round(viewport.scrollHeight - viewport.scrollTop - viewport.clientHeight) };
}

/** The conversation is not on the screen and was left scrolled up: whoever comes back stands there again. */
export const leftScrolledUp = (key: string): boolean => positions.get(key)?.mode === 'anchor';

/** Saves how the conversation was left. A transcript with no rows keeps the earlier entry. */
export function saveTranscriptPosition(key: string | undefined, viewport: HTMLElement, following: boolean): void {
  if (!key || viewport.querySelector('[data-transcript-row-id]') === null) return;
  const anchor = following ? null : visibleAnchor(viewport);
  if (!following && anchor === null) return;
  const position: TranscriptPosition = anchor === null ? { mode: 'follow' } : { mode: 'anchor', id: anchor.id, offset: Math.round(anchor.offset) };
  positions.delete(key);
  positions.set(key, position);
  if (positions.size > LIMIT) positions.delete(positions.keys().next().value as string);
  reportActiveUIEvent({ level: 'debug', event: 'transcript.position.saved', surface: 'chat', conversation_id: key, fields: {
    mode: position.mode, anchor_id: position.mode === 'anchor' ? position.id : '', anchor_offset: position.mode === 'anchor' ? position.offset : 0, ...where(viewport) } });
}

/**
 * Restores a conversation on mount: its saved message and offset, or else the latest (first open this
 * session, left following, or the saved message is no longer loaded). Returns true when anchored.
 */
export function restoreTranscriptPosition(key: string | undefined, viewport: HTMLElement, scrollToLatest: () => void): boolean {
  const saved = key ? positions.get(key) : undefined;
  let result = 'latest';
  if (saved?.mode === 'anchor') {
    const request: TranscriptRestoreRequest = { id: saved.id, offset: saved.offset, restored: false };
    viewport.querySelector('.gormlinTranscript__window')?.dispatchEvent(new CustomEvent(TRANSCRIPT_RESTORE_EVENT, { detail: request }));
    result = request.restored ? 'anchored' : 'anchor_missing_latest';
  }
  if (result !== 'anchored') scrollToLatest();
  if (key) reportActiveUIEvent({ level: 'debug', event: 'transcript.position.restored', surface: 'chat', conversation_id: key, fields: {
    mode: saved?.mode === 'anchor' ? 'anchor' : 'follow', saved: saved !== undefined, anchor_id: saved?.mode === 'anchor' ? saved.id : '',
    anchor_offset: saved?.mode === 'anchor' ? saved.offset : 0, result, ...where(viewport) } });
  return result === 'anchored';
}
