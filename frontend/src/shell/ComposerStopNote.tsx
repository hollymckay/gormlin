import { useBoardPaneContext } from './boardPaneContext';
import type { StopNote } from './useStopNotes';

/** The answer to the last Stop press. The status region is always here, so a screen reader hears each line, and only from
 * a chat that is on screen. With a chat on the Board there can be several, so each line then says which chat it is about. */
export function ComposerStopNote({ note }: { readonly note?: StopNote }) {
  const board = useBoardPaneContext();
  const named = board?.enabled === true && Object.keys(board.placements).length > 0;
  return <div role="status">{note ? <p key={note.pressedAt} className="gormlinComposer__imageNote gormlinComposer__stopNote">
    {named && note.chat ? <span className="gormlin-visually-hidden">{note.chat}: </span> : null}{note.text}</p> : null}</div>;
}
