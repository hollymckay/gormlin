import './ComposerQueueJump.css';

/** While the agent is running and there is text in the composer, the person
 * keeps both controls in view: Send now (delivers at once and interrupts the
 * running turn) and Stop. Enter still queues the message. */
export function ComposerQueueJump({ visible, canSendNow, stopping, onSendNow, onStop }: {
  readonly visible: boolean;
  readonly canSendNow: boolean;
  readonly stopping: boolean;
  readonly onSendNow: () => void;
  readonly onStop?: () => void;
}) {
  if (!visible) return null;
  return <span className="gormlinComposer__queueJump">
    <button type="button" className="gormlinComposer__queueJumpButton target-size" disabled={!canSendNow} aria-keyshortcuts="Control+Enter Meta+Enter"
      title="Send now: deliver this message at once and interrupt the running turn (Ctrl or Cmd+Enter)"
      onClick={onSendNow}>Send now</button>
    {onStop !== undefined && <button type="button" className="gormlinComposer__queueJumpButton target-size"
      title="Stop the running turn" aria-label="Stop current chat" data-stopping={stopping ? '' : undefined} onClick={onStop}>Stop</button>}
  </span>;
}
