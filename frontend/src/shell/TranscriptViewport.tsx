import { useLayoutEffect, useRef, useState, type FocusEvent, type KeyboardEvent, type PointerEvent, type ReactNode, type TouchEvent } from 'react';
import '../primitives/target-size/target-size.css';
import { observeTranscriptOverflow } from './transcriptOverflowDiagnostics';
import { reportTranscriptScrollDecision } from './transcriptScrollDiagnostics';
import { OlderHistoryControl, useTranscriptHistory, type OlderTranscriptHistory } from './TranscriptOlderHistory';
import { restoreTranscriptPosition, saveTranscriptPosition, takeTranscriptWindowWrite } from './transcriptPosition';
import './TranscriptViewport.css';

const BOTTOM_TOLERANCE_PX = 24;

export interface TranscriptViewportProps {
  readonly revision: string;
  readonly children: ReactNode;
  readonly olderHistory?: OlderTranscriptHistory;
  /** The conversation shown; its position is saved when it is left and restored when it comes back. */
  readonly positionKey?: string;
}

function isAtBottom(element: HTMLElement): boolean {
  return element.scrollHeight - element.scrollTop - element.clientHeight <= BOTTOM_TOLERANCE_PX;
}

/** Owns chat scrolling so transcript rendering stays a pure content surface. */
export function TranscriptViewport({ revision, children, olderHistory, positionKey }: TranscriptViewportProps) {
  const frameRef = useRef<HTMLDivElement | null>(null);
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const followLatestRef = useRef(true);
  const initializedRef = useRef(false);
  const previousRevisionRef = useRef(revision);
  const activeScrollKeysRef = useRef(new Set<string>());
  const scrollbarDragRef = useRef(false);
  const touchScrollRef = useRef(false);
  const touchStartYRef = useRef<number | null>(null);
  const wheelTimerRef = useRef<number | null>(null);
  const programmaticScrollTopRef = useRef<number | null>(null);
  const layoutScrollTopRef = useRef<number | null>(null);
  const geometryRef = useRef<{ top: number; height: number; viewport: number } | null>(null);
  const [newerCount, setNewerCount] = useState(0);
  const older = useTranscriptHistory(olderHistory);
  const loadOlder = (manual = false) => {
    const viewport = viewportRef.current;
    if (viewport && older.load(viewport, manual)) followLatestRef.current = false;
  };

  function hasActiveScrollGesture(): boolean {
    return activeScrollKeysRef.current.size > 0 || scrollbarDragRef.current ||
      touchScrollRef.current || wheelTimerRef.current !== null;
  }

  function scrollToLatest(viewport: HTMLElement): void {
    const before = viewport.scrollTop;
    viewport.scrollTop = viewport.scrollHeight;
    programmaticScrollTopRef.current = null;
    programmaticScrollTopRef.current = viewport.scrollTop === before ? null : viewport.scrollTop;
    geometryRef.current = geometry(viewport);
    layoutScrollTopRef.current = null;
    followLatestRef.current = true;
    setNewerCount(0);
  }

  function geometry(viewport: HTMLElement) {
    return { top: viewport.scrollTop, height: viewport.scrollHeight, viewport: viewport.clientHeight };
  }

  function settleGesture(): void {
    const viewport = viewportRef.current;
    if (!hasActiveScrollGesture() && viewport !== null && isAtBottom(viewport)) {
      followLatestRef.current = true;
      setNewerCount(0);
    }
  }

  function handleWheel(deltaY: number): void {
    layoutScrollTopRef.current = null;
    if (deltaY < 0) { followLatestRef.current = false; loadOlder(); }
    if (wheelTimerRef.current !== null) window.clearTimeout(wheelTimerRef.current);
    wheelTimerRef.current = window.setTimeout(() => {
      wheelTimerRef.current = null;
      settleGesture();
    }, 140);
  }

  function finishScrollbarDrag(): void {
    if (!scrollbarDragRef.current) return;
    scrollbarDragRef.current = false;
    settleGesture();
  }

  function handleKeyDown(event: KeyboardEvent<HTMLDivElement>): void {
    if (event.target !== event.currentTarget) return;
    if (!['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End'].includes(event.key)) return;
    layoutScrollTopRef.current = null;
    activeScrollKeysRef.current.add(event.key);
    if (['ArrowUp', 'PageUp', 'Home'].includes(event.key)) { followLatestRef.current = false; loadOlder(); }
  }

  function handleKeyUp(event: KeyboardEvent<HTMLDivElement>): void {
    if (!['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End'].includes(event.key)) return;
    if (!activeScrollKeysRef.current.has(event.key)) return;
    activeScrollKeysRef.current.delete(event.key);
    settleGesture();
  }

  function handleBlurCapture(event: FocusEvent<HTMLDivElement>): void {
    if (event.currentTarget.contains(event.relatedTarget as Node | null)) return;
    activeScrollKeysRef.current.clear();
    settleGesture();
  }

  function handlePointerDown(event: PointerEvent<HTMLDivElement>): void {
    const viewport = viewportRef.current;
    if (viewport === null) return;
    const rect = viewport.getBoundingClientRect();
    const scrollbarWidth = viewport.offsetWidth - viewport.clientWidth;
    const rtl = getComputedStyle(viewport).direction === 'rtl';
    const inScrollbar = scrollbarWidth > 0 && (rtl
      ? event.clientX <= rect.left + scrollbarWidth
      : event.clientX >= rect.right - scrollbarWidth);
    if (!inScrollbar) return;
    layoutScrollTopRef.current = null;
    scrollbarDragRef.current = true;
    followLatestRef.current = false;
  }

  function handleTouchStart(event: TouchEvent<HTMLDivElement>): void {
    touchStartYRef.current = event.touches[0]?.clientY ?? null;
  }

  function handleTouchMove(event: TouchEvent<HTMLDivElement>): void {
    const nextY = event.touches[0]?.clientY;
    const previousY = touchStartYRef.current;
    if (nextY === undefined || previousY === null || Math.abs(nextY - previousY) <= 2) return;
    layoutScrollTopRef.current = null;
    touchScrollRef.current = true;
    if (nextY > previousY) { followLatestRef.current = false; loadOlder(); }
    touchStartYRef.current = nextY;
  }

  function finishTouchScroll(): void {
    if (!touchScrollRef.current) {
      touchStartYRef.current = null;
      return;
    }
    touchScrollRef.current = false;
    touchStartYRef.current = null;
    settleGesture();
  }

  useLayoutEffect(() => {
    const viewport = viewportRef.current;
    if (viewport === null) return;
    const changed = revision !== previousRevisionRef.current;
    const prepended = older.restore(viewport, !followLatestRef.current);
    if (prepended) { programmaticScrollTopRef.current = viewport.scrollTop; geometryRef.current = geometry(viewport); }
    if (!initializedRef.current) {
      if (restoreTranscriptPosition(positionKey, viewport, () => scrollToLatest(viewport))) followLatestRef.current = false;
      initializedRef.current = true;
    } else if (followLatestRef.current) {
      scrollToLatest(viewport);
    } else if (changed && !prepended) {
      setNewerCount((count) => count + 1);
    }
    previousRevisionRef.current = revision;
  }, [revision, olderHistory?.prependCount]);

  useLayoutEffect(() => {
    const frame = frameRef.current;
    const viewport = viewportRef.current;
    if (frame === null || viewport === null || typeof ResizeObserver === 'undefined') return undefined;
    geometryRef.current = geometry(viewport);
    const observer = new ResizeObserver(() => {
      const previous = geometryRef.current;
      const current = geometry(viewport);
      const changed = previous !== null && (previous.height !== current.height || previous.viewport !== current.viewport);
      // Match only the browser's exact clamp after a measured size change.
      // Other scroll positions remain user or assistive-technology input.
      if (changed && !hasActiveScrollGesture() && previous !== null && previous.top !== current.top) {
        layoutScrollTopRef.current = Math.max(0, Math.min(previous.top, current.height - current.viewport));
      }
      if (changed && previous !== null) {
        reportTranscriptScrollDecision('resize_observer_geometry', previous, current,
          followLatestRef.current, followLatestRef.current, hasActiveScrollGesture(),
          layoutScrollTopRef.current ?? -1);
      }
      geometryRef.current = current;
      if (!initializedRef.current || !followLatestRef.current) return;
      scrollToLatest(viewport);
    });
    observer.observe(frame);
    observer.observe(viewport);
    const transcript = viewport.querySelector('.gormlinTranscript__measure');
    if (transcript instanceof HTMLElement) observer.observe(transcript);
    return () => {
      observer.disconnect();
      if (wheelTimerRef.current !== null) window.clearTimeout(wheelTimerRef.current);
    };
  }, []);

  // The chat lets go of older turns only while nobody stands among them.
  useLayoutEffect(() => olderHistory?.watchReader(() => !followLatestRef.current), [olderHistory !== undefined]);

  useLayoutEffect(() => {
    const viewport = viewportRef.current;
    return () => { if (viewport !== null) saveTranscriptPosition(positionKey, viewport, followLatestRef.current); };
  }, []);

  useLayoutEffect(() => {
    const release = (): void => finishScrollbarDrag();
    window.addEventListener('pointerup', release);
    window.addEventListener('pointercancel', release);
    return () => {
      window.removeEventListener('pointerup', release);
      window.removeEventListener('pointercancel', release);
    };
  }, []);

  useLayoutEffect(() => {
    const viewport = viewportRef.current;
    if (viewport === null) return undefined;
    return observeTranscriptOverflow(viewport);
  }, []);

  function handleScroll(): void {
    const viewport = viewportRef.current;
    if (viewport === null) return;
    const current = geometry(viewport);
    const previous = geometryRef.current ?? current;
    const followBefore = followLatestRef.current;
    const gestureActive = hasActiveScrollGesture();
    const expectedTop = programmaticScrollTopRef.current;
    const windowWrite = takeTranscriptWindowWrite(viewport);
    if (expectedTop !== null && Math.abs(viewport.scrollTop - expectedTop) < 1) {
      programmaticScrollTopRef.current = null;
      geometryRef.current = current;
      return;
    }
    programmaticScrollTopRef.current = null;
    // A row-measurement correction or restore by TranscriptWindow is not the user leaving the latest.
    if (windowWrite && !gestureActive) {
      geometryRef.current = current;
      if (followBefore) scrollToLatest(viewport);
      return;
    }
    const layoutTop = layoutScrollTopRef.current;
    if (!gestureActive && layoutTop !== null && Math.abs(current.top - layoutTop) < 1) {
      layoutScrollTopRef.current = null;
      geometryRef.current = current;
      return;
    }
    const dimensionsChanged = previous.height !== current.height || previous.viewport !== current.viewport;
    if (!gestureActive && dimensionsChanged) {
      const clampedPriorTop = Math.max(0, Math.min(previous.top, current.height - current.viewport));
      const priorFollowStillAtBottom = followBefore && isAtBottom(viewport);
      const exactLayoutClamp = Math.abs(current.top - clampedPriorTop) < 1;
      if (exactLayoutClamp || priorFollowStillAtBottom) {
        layoutScrollTopRef.current = current.top;
        geometryRef.current = current;
        reportTranscriptScrollDecision('layout_scroll_before_resize_observer', previous, current,
          followBefore, followLatestRef.current, false, clampedPriorTop);
        if (followBefore) scrollToLatest(viewport);
        return;
      }
    }
    layoutScrollTopRef.current = null;
    geometryRef.current = current;
    followLatestRef.current = isAtBottom(viewport);
    if (followBefore !== followLatestRef.current || dimensionsChanged) {
      reportTranscriptScrollDecision(gestureActive ? 'active_user_gesture' : 'unattributed_scroll', previous, current,
        followBefore, followLatestRef.current, gestureActive, layoutTop ?? -1);
    }
    older.remember(viewport);
    if (current.top < previous.top) loadOlder();
    if (followLatestRef.current && newerCount > 0) setNewerCount(0);
  }

  function jumpToLatest(): void {
    const viewport = viewportRef.current;
    if (viewport === null) return;
    scrollToLatest(viewport);
  }

  return (
    <div ref={frameRef} className="transcriptViewport">
      <div ref={viewportRef} className="transcriptViewport__scroller" role="group"
        aria-label="Conversation transcript scroll area" tabIndex={-1} onScroll={handleScroll}
        onWheel={(event) => { if (event.deltaY !== 0) handleWheel(event.deltaY); }}
        onKeyDown={handleKeyDown} onKeyUp={handleKeyUp} onBlurCapture={handleBlurCapture}
        onPointerDown={handlePointerDown}
        onTouchStart={handleTouchStart} onTouchMove={handleTouchMove}
        onTouchEnd={finishTouchScroll} onTouchCancel={finishTouchScroll}>
        {olderHistory?.hasOlder && <OlderHistoryControl label={older.label} loading={older.loading} onLoad={() => loadOlder(true)} />}
        {children}
      </div>
      {newerCount > 0 ? (
        <button type="button" className="transcriptViewport__jump target-size" onClick={jumpToLatest}>
          {newerCount === 1 ? 'New update · jump to latest' : `${newerCount} updates · jump to latest`}
        </button>
      ) : null}
    </div>
  );
}

export default TranscriptViewport;
