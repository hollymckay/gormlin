import { useCallback, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { DAGMutation, DAGTaskCommand } from '../bridge/generated/dag.gen';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';

const text = (cause: unknown): string => {
  if (cause instanceof Error && cause.message) return cause.message;
  if (typeof cause === 'object' && cause !== null && 'message' in cause && typeof cause.message === 'string') return cause.message;
  return 'That did not go through.';
};

export interface DAGTaskActions {
  readonly pending: boolean;
  readonly receipt: DAGMutation | null;
  readonly error: string | null;
  readonly scope: Pick<DAGTaskCommand, 'run_id' | 'task_id'> | null;
  readonly issue: (command: DAGTaskCommand) => Promise<void>;
}

type TaskFeedback = Pick<DAGTaskActions, 'receipt' | 'error' | 'scope'> & { readonly command_id: string };

/** Only the latest command owns feedback, but every outstanding control counts as pending without blocking another. */
export function useDAGTaskActions(client: HostClient, refresh: () => Promise<void>): DAGTaskActions {
  const [inFlight, setInFlight] = useState(0);
  const [feedback, setFeedback] = useState<TaskFeedback | null>(null);
  const issue = useCallback(async (command: DAGTaskCommand) => {
    const { command_id, run_id, task_id } = command;
    setFeedback({ command_id, scope: { run_id, task_id }, receipt: null, error: null });
    setInFlight((count) => count + 1);
    let settled = false;
    try {
      const receipt = await client.controlDAG(command);
      setFeedback((current) => current?.command_id === command_id ? { ...current, receipt } : current);
      settled = true;
    } catch (cause) {
      const error = text(cause);
      setFeedback((current) => current?.command_id === command_id ? { ...current, error } : current);
      reportActiveUIEvent({ level: 'warn', event: 'jobs.task_control.failed', surface: 'jobs', cause: error,
        fields: { run_id, task_id, command_id } });
    }
    finally { setInFlight((count) => count - 1); }
    // The control went through; a failed read after it is the host's own, logged and read again on the next push.
    if (settled) { try { await refresh(); } catch (cause) { reportActiveUIEvent({ level: 'warn', event: 'jobs.task_control.read_failed', surface: 'jobs', cause: text(cause), fields: { run_id: command.run_id } }); } }
  }, [client, refresh]);
  return { pending: inFlight > 0, receipt: feedback?.receipt ?? null, error: feedback?.error ?? null,
    scope: feedback?.scope ?? null, issue };
}
