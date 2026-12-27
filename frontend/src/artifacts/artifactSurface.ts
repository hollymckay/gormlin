import { createContext, useContext, type ReactNode } from 'react';
import type { ArtifactToolResult } from '../shell/artifactDocument';
import type { ArtifactSurfaceKind } from './artifactHelpers';
import type { ArtifactClient, ArtifactReceipt } from './artifactTypes';

/** The artifact chosen for one conversation, and why it was chosen (the log's cause). */
export interface ArtifactSelection {
  readonly conversationId: string;
  readonly receipt: ArtifactReceipt;
  readonly cause: string;
  /** Changes with every choice, so a viewer can tell "the same artifact chosen again" from "nothing new". */
  readonly nonce: number;
  /** What had focus when the operator chose it (null for an auto-open): Close gives focus back there. */
  readonly opener: HTMLElement | null;
}

/**
 * What the chat cards, the Artifacts tab and the Board's review slot share: one client on the host's artifact
 * routes and one selection for the active conversation. The shell owns the value (useArtifactSurface).
 */
export interface ArtifactSurfaceValue {
  readonly client: ArtifactClient;
  readonly conversationId: string | undefined;
  /** The selection for the ACTIVE conversation; null when none was made there. */
  readonly selection: ArtifactSelection | null;
  /** Counts artifacts created in the live turn; list views read again when it changes. */
  readonly revision: number;
  /** Board is the visible stage and its review slot is mounted: an auto-open would be seen. */
  readonly boardSlotVisible: boolean;
  /** Chooses an artifact without moving anywhere; logs artifact.opened for the surface that will show it. */
  readonly select: (receipt: ArtifactReceipt, surface: ArtifactSurfaceKind, cause: string) => void;
  /** Clears the selection for the active conversation (the Board slot's Close, which logs artifact.closed itself). */
  readonly clear: () => void;
  /** An explicit Open: selects the artifact and brings the Artifacts tab to the front. */
  readonly openInTab: (receipt: ArtifactReceipt) => void;
  /**
   * The card for the artifact tool's result. The shell supplies it, so a transcript row depends only on this context and
   * not on the preview renderers (which a plain row, or a bundle of rows alone, should not have to load).
   */
  readonly renderCard: (result: ArtifactToolResult) => ReactNode;
  /** The Board's review slot calls this while mounted so the shell knows the slot exists. */
  readonly registerSlot: () => () => void;
}

export const ArtifactSurfaceContext = createContext<ArtifactSurfaceValue | null>(null);

/** null outside the shell (a bare transcript row in a test or a detached view): callers draw nothing artifact-specific. */
export function useArtifactSurface(): ArtifactSurfaceValue | null {
  return useContext(ArtifactSurfaceContext);
}
