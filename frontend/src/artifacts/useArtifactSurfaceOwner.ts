import { createElement, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { ArtifactToolCard } from '../shell/ArtifactToolCard';
import type { ShellMessage } from '../shell/transcriptModel';
import { artifactResultOf } from '../shell/transcriptToolResultParsing';
import { isHostArtifactId } from '../shell/artifactDocument';
import type { ArtifactToolResult } from '../shell/artifactDocument';
import { findByDigest } from '../shell/useArtifactToolReceipt';
import { bridgeArtifactClient } from './bridgeArtifactClient';
import { reportRenderFailure } from './artifactFailureGate';
import { getAutoOpen } from './artifactPreferences';
import { artifactAutoOpenDecision, artifactOpened } from './artifactHelpers';
import type { ArtifactSurfaceKind } from './artifactHelpers';
import type { ArtifactSelection, ArtifactSurfaceValue } from './artifactSurface';
import { opensAutomatically } from './artifactTypes';
import type { ArtifactClient, ArtifactReceipt } from './artifactTypes';

type Requests = Parameters<typeof bridgeArtifactClient>[0];

/** A tool call that completed within this long of being seen counts as part of the live turn even if its start was missed. */
const LIVE_WINDOW_MS = 15_000;

interface Scan { conversationId: string | undefined; seeded: boolean; running: Set<string>; handled: Set<string> }

async function receiptOf(client: ArtifactClient, found: ArtifactToolResult): Promise<ArtifactReceipt> {
  if (found.kind === 'ref') return found.id !== '' ? client.read(found.id, found.version) : findByDigest(client, found.conversation, found.digest, found.version);
  if (found.kind === 'legacy' && !isHostArtifactId(found.receipt.id)) {
    // An older result has no id: use the host's record when it has one, else the result's own stand-in.
    try { return await findByDigest(client, found.receipt.conversation, found.receipt.digest, found.receipt.version); } catch { return found.receipt; }
  }
  return found.receipt;
}

/**
 * Owns what the chat cards, the Artifacts tab and the Board's review slot share, and decides what an artifact created
 * in the live turn does: a text-like artifact opens in the Board slot when Board is the visible stage and the slot is
 * showing; otherwise it only puts a badge on the Artifacts tab. Nothing here moves the operator to another stage.
 */
export function useArtifactSurfaceOwner({ requests, activeId, messages, stageTab, chatShown, openStage }: {
  requests: Requests; activeId: string | undefined; messages: readonly ShellMessage[]; stageTab: string;
  /** The compact layout is showing Chat, so no stage is on screen. */
  chatShown: boolean; openStage: (tab: 'artifacts') => void;
}): { value: ArtifactSurfaceValue; badge: number } {
  const client = useMemo(() => bridgeArtifactClient(requests), [requests]);
  const [selected, setSelected] = useState<ArtifactSelection | null>(null);
  const [revision, setRevision] = useState(0);
  const [badge, setBadge] = useState(0);
  const [slots, setSlots] = useState(0);
  const nonce = useRef(0);
  const boardSlotVisible = slots > 0 && stageTab === 'board' && !chatShown;
  const latest = useRef({ boardSlotVisible, artifactsTabShown: stageTab === 'artifacts' && !chatShown, activeId });
  latest.current = { boardSlotVisible, artifactsTabShown: stageTab === 'artifacts' && !chatShown, activeId };

  const choose = useCallback((conversationId: string, receipt: ArtifactReceipt, cause: string, opener: HTMLElement | null = null) => {
    nonce.current += 1;
    setSelected({ conversationId, receipt, cause, nonce: nonce.current, opener });
  }, []);
  const select = useCallback((receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, cause: string) => {
    if (latest.current.activeId === undefined) return;
    // The control that was used (a card's Open, a library row) is where Close gives focus back to.
    const focused = document.activeElement;
    choose(latest.current.activeId, receipt, cause, focused instanceof HTMLElement && focused !== document.body ? focused : null);
    if (surface === 'artifacts_tab') artifactOpened(receipt, surface, cause);
  }, [choose]);
  const openInTab = useCallback((receipt: ArtifactReceipt) => { select(receipt, 'artifacts_tab', 'open_click'); openStage('artifacts'); }, [select, openStage]);
  const clear = useCallback(() => { setSelected((current) => (current !== null && current.conversationId === latest.current.activeId ? null : current)); }, []);
  const registerSlot = useCallback(() => { setSlots((count) => count + 1); return () => setSlots((count) => count - 1); }, []);

  // The badge says "something arrived while you were elsewhere": looking at the tab clears it, and so does another chat.
  useEffect(() => { if (stageTab === 'artifacts' && !chatShown) setBadge(0); }, [stageTab, chatShown]);
  useEffect(() => { setBadge(0); }, [activeId]);

  const created = useCallback((receipt: ArtifactReceipt, conversationId: string) => {
    setRevision((value) => value + 1);
    if (!opensAutomatically(receipt.family)) { artifactAutoOpenDecision(receipt, 'drawn_inline_in_chat'); return; }
    if (!getAutoOpen()) { artifactAutoOpenDecision(receipt, 'auto_open_turned_off'); return; }
    const now = latest.current;
    if (now.activeId !== conversationId) { artifactAutoOpenDecision(receipt, 'conversation_no_longer_active'); return; }
    // Someone reading in the Artifacts tab keeps their place; the new artifact is in the list they can reach.
    if (now.artifactsTabShown) { artifactAutoOpenDecision(receipt, 'artifacts_tab_already_shown'); return; }
    // The choice is recorded either way, so the Board slot and the Artifacts tab open on it when the operator gets there.
    choose(conversationId, receipt, now.boardSlotVisible ? 'auto_open_board_slot' : 'auto_open_deferred');
    if (now.boardSlotVisible) { artifactAutoOpenDecision(receipt, 'board_slot'); return; }
    setBadge((count) => count + 1);
    artifactAutoOpenDecision(receipt, 'badge_on_artifacts_tab');
  }, [choose]);

  // Live detection: an artifact call seen running and then done, in the active conversation. Calls already done when a
  // conversation first loads are history and open nothing.
  const scan = useRef<Scan>({ conversationId: undefined, seeded: false, running: new Set(), handled: new Set() });
  useEffect(() => {
    const state = scan.current;
    if (state.conversationId !== activeId) { state.conversationId = activeId; state.seeded = false; state.running.clear(); state.handled.clear(); }
    if (activeId === undefined) return;
    const fresh: { id: string; found: ArtifactToolResult }[] = [];
    for (const row of messages) {
      if (row.notice) continue;
      for (const segment of row.segments) {
        if (segment.kind !== 'tool-call' || segment.toolCall.kind !== 'live-tool-call' || segment.toolCall.name !== 'artifact') continue;
        const call = segment.toolCall;
        if (call.status === 'running') { state.running.add(call.toolCallId); continue; }
        if (call.status !== 'done' || state.handled.has(call.toolCallId)) continue;
        state.handled.add(call.toolCallId);
        const completed = call.completedAt ? Date.parse(call.completedAt) : Number.NaN;
        const recent = state.seeded && Number.isFinite(completed) && Date.now() - completed < LIVE_WINDOW_MS;
        if (!state.running.has(call.toolCallId) && !recent) continue;
        const found = artifactResultOf('artifact', call.blocks);
        if (found) fresh.push({ id: call.toolCallId, found });
      }
    }
    if (messages.length > 0) state.seeded = true;
    for (const { found } of fresh) {
      void receiptOf(client, found).then((receipt) => created(receipt, activeId)).catch((cause: unknown) => {
        // The receipt could not be read back: the card in chat shows its own error; this says why nothing opened.
        reportRenderFailure(cause instanceof Error ? cause.message || cause.name : 'auto_open_receipt_unreadable', 'shell',
          { conversation: activeId, id: found.kind === 'ref' ? found.id : found.receipt.id, version: found.kind === 'ref' ? found.version : found.receipt.version, family: 'unknown', size: 0, digest: 'unavailable', surface: 'artifacts_tab' });
      });
    }
  }, [messages, activeId, client, created]);

  const renderCard = useCallback((result: ArtifactToolResult): ReactNode => createElement(ArtifactToolCard, { result }), []);
  const selection = selected !== null && selected.conversationId === activeId ? selected : null;
  const value = useMemo<ArtifactSurfaceValue>(() => ({
    client, conversationId: activeId, selection, revision, boardSlotVisible, select, clear, openInTab, registerSlot, renderCard,
  }), [client, activeId, selection, revision, boardSlotVisible, select, clear, openInTab, registerSlot, renderCard]);
  return { value, badge };
}
