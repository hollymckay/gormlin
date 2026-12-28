import { useRef } from 'react';
import type { HostClient } from '../bridge/client';
import type { WorkspaceScope } from '../bridge/conversationWorkspaceClient';
import { Modal } from '../primitives/modal/Modal';
import { StatusIndicator } from '../primitives/status-indicator/StatusIndicator';
import { stateFor } from '../state-vocab';
import { useConversationWorkspace } from './useConversationWorkspace';
import './ConversationWorkspaceDialog.css';

export interface WorkspaceTarget { readonly scope: WorkspaceScope; readonly title: string }
export function ConversationWorkspaceDialog({ client, principal, target, open, onClose }: {
  readonly client: HostClient; readonly principal: string; readonly target: WorkspaceTarget;
  readonly open: boolean; readonly onClose: () => void;
}) {
  const control = useConversationWorkspace(client, principal, target.scope);
  const chooseRef = useRef<HTMLButtonElement>(null);
  const canChange = control.loaded && control.selection && !control.intent && !control.busy;
  const status = control.error ? 'holding' : control.busy || control.choosing ? 'loading' : control.saved || control.selection ? 'applied' : 'no-data';
  const note = control.error || (control.choosing ? 'Choose a repository in the native folder picker.'
    : control.picker?.selection?.cause === 'repository_not_confirmed' ? 'The chosen folder could not be confirmed as a Git working tree.'
    : control.picker?.selection?.cause === 'workspace_path_not_absolute' ? 'The chosen folder path is not absolute.'
    : control.picker?.selection?.cause === 'workspace_path_unavailable' ? 'The chosen folder is unavailable or could not be inspected.'
    : control.picker?.selection?.cause === 'workspace_path_not_directory' ? 'The chosen path is not a directory.'
    : control.picker?.selection?.cause === 'workspace_resolution_failed' ? 'The chosen folder could not be resolved.'
    : control.picker?.selection?.status === 'failed' ? 'The native picker could not complete.'
    : control.picker?.selection?.status === 'cancelled' ? 'Repository selection cancelled.'
    : control.saved ? 'Repository setting saved and read back.'
    : control.intent ? 'A repository request is retained. Read its state or retry that request.'
    : control.busy ? 'Reading repository settings…' : 'Applies to this conversation at once, also while it is working. Helpers and jobs already running keep their folder.');
  return <Modal open={open} onClose={onClose} title={`Repository · ${target.title}`} initialFocusRef={chooseRef} className="conversationWorkspaceDialog">
    <dl className="conversationWorkspaceDialog__selection">
      <dt>Conversation repository</dt><dd>{control.selection ? control.selection.path || 'Use default repository' : 'Not observed'}</dd>
      {!control.selection?.path && <><dt>Current default</dt><dd>{control.defaults?.path || 'Not observed'}</dd></>}
    </dl>
    <p className="conversationWorkspaceDialog__status" role="status"><StatusIndicator state={stateFor(status)} /><span>{note}</span></p>
    <div className="conversationWorkspaceDialog__actions">
      <button ref={chooseRef} type="button" onClick={() => void control.choose()} disabled={!canChange}>Choose repository</button>
      <button type="button" onClick={() => void control.useDefault()} disabled={!canChange || !control.selection?.path}>Use default</button>
      {control.choosing && <button type="button" onClick={() => void control.cancel()} disabled={control.busy}>Cancel picker</button>}
      <button type="button" onClick={() => void control.read()} disabled={control.busy || !control.loaded}>Refresh</button>
      {control.intent && !control.choosing && !control.canForget && <button type="button" onClick={() => void control.retry()} disabled={control.busy}>Retry saved request</button>}
      {control.canForget && <button type="button" onClick={() => void control.forget()} disabled={control.busy}>Clear finished request</button>}
    </div>
  </Modal>;
}
