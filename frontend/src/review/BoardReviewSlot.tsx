import { useEffect, useRef, useState } from 'react';
import { ArtifactViewer } from '../artifacts/ArtifactViewer';
import { artifactClosed, artifactOpened } from '../artifacts/artifactHelpers';
import { useArtifactSurface } from '../artifacts/artifactSurface';
import { useStableReceipt } from '../artifacts/useStableReceipt';
import { ReviewPane, type ReviewAttributionProjection } from './ReviewPane';
import { returnFocusAfterClose, SlotCloseScope } from './slotClose';
import type { ReviewModel } from './useReview';
import '../artifacts/artifacts.css';

/**
 * The Board's review slot. It shows only what was chosen: the active conversation's selected artifact (no selection,
 * no artifact: the layout does not draw the slot at all), or a pending change. A change that IS pending keeps the slot:
 * the slot then offers Change | Artifact with Change selected and the change's state on its tab, and a new pending
 * change always brings Change back. An artifact never takes the place of a review that is waiting. An opened artifact
 * has one Close button (and Escape with focus inside) that clears the selection and gives focus back to what opened it.
 */
export function BoardReviewSlot({ model, projection, onSelectRetained, onClose }: {
  readonly model: ReviewModel; readonly projection?: ReviewAttributionProjection; readonly onSelectRetained?: (runId: string, proposalId: string) => void; readonly onClose?: () => void;
}) {
  const surface = useArtifactSurface();
  const register = surface?.registerSlot;
  useEffect(() => register?.(), [register]);
  const client = surface?.client;
  const selection = surface?.selection ?? null;
  const artifact = useStableReceipt(selection?.receipt ?? null);
  const proposal = model.proposal;
  const pending = proposal !== null;
  const [tab, setTab] = useState<'change' | 'artifact'>('change');
  const proposalId = proposal?.proposal_id ?? '';
  useEffect(() => { setTab('change'); }, [proposalId]);
  const viewerShown = artifact !== null && (!pending || tab === 'artifact');
  // artifact.opened is said once per choice, and only when the choice is actually in front of the operator.
  const opened = useRef(0);
  useEffect(() => {
    if (!viewerShown || !selection || selection.nonce === opened.current || selection.receipt.id !== artifact?.id) return;
    opened.current = selection.nonce;
    artifactOpened(selection.receipt, 'board_slot', selection.cause);
  }, [viewerShown, selection, artifact]);
  const closeArtifact = (cause: string): void => {
    if (!artifact || !surface) return;
    artifactClosed(artifact, 'board_slot', cause);
    surface.clear();
    returnFocusAfterClose(selection?.opener ?? null);
  };
  const closeReview = onClose ? () => { onClose(); returnFocusAfterClose(null); } : undefined;
  const escape = viewerShown ? () => closeArtifact('escape') : pending ? closeReview : undefined;
  const viewer = artifact && client ? <div className="boardArtifactSlot__viewer">
    <div className="boardArtifactSlot__bar"><button type="button" onClick={() => closeArtifact('close_button')}>Close</button></div>
    <ArtifactViewer key={artifact.id} receipt={artifact} client={client} surface="board_slot" />
  </div> : null;
  if (!pending || !viewer) return <SlotCloseScope onEscape={escape}><ReviewPane model={model} projection={projection} onSelectRetained={onSelectRetained} onClose={closeReview} emptyState={viewer ?? undefined} /></SlotCloseScope>;
  const state = proposal.state.replace(/_/g, ' ');
  return <SlotCloseScope onEscape={escape}><div className="boardArtifactSlot">
    <div className="boardArtifactSlot__tabs" role="tablist" aria-label="Change and artifact">
      <button type="button" role="tab" aria-selected={tab === 'change'} onClick={() => setTab('change')}>Change<span className="boardArtifactSlot__dot"> · {state}</span></button>
      <button type="button" role="tab" aria-selected={tab === 'artifact'} onClick={() => setTab('artifact')}>Artifact{selection && selection.receipt.id === artifact?.id && tab === 'change' && selection.cause !== 'library_select' ? <span className="boardArtifactSlot__dot" aria-label="new"> •</span> : null}</button>
    </div>
    <div className="boardArtifactSlot__panel" role="tabpanel">
      {tab === 'change' ? <ReviewPane model={model} projection={projection} onSelectRetained={onSelectRetained} onClose={closeReview} />
        : <><p className="boardArtifactSlot__empty" role="status">{proposal.state === 'shown' ? 'A diff is open here.' : `A change is waiting for review (${state}).`} <button type="button" onClick={() => setTab('change')}>Show change</button></p>{viewer}</>}
    </div>
  </div></SlotCloseScope>;
}
