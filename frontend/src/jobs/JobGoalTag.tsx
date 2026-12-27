import { useCallback, useEffect, useRef, useState, type ReactElement } from 'react';
import type { HostClient } from '../bridge/client';
import type { JobGoalChoice } from '../bridge/generated/jobs.gen';
import { splitErrorCode } from '../diagnostics/diagnosticPlainText';

const goalLabel = (goal: JobGoalChoice): string => goal.objective.length > 72 ? `${goal.objective.slice(0, 72)}.` : goal.objective || goal.goal_id;
const sentence = (text: string): string => text.charAt(0).toUpperCase() + text.slice(1);
const messageOf = (error: unknown): string => error instanceof Error ? error.message : typeof error === 'object' && error !== null && 'message' in error && typeof error.message === 'string' ? error.message : 'The goal request failed.';
/** What the operator reads: the host's words without the leading "ERR-NAME:" code (the log keeps the whole message); a message that is only a code keeps it. */
const shownOf = (error: unknown): string => { const text = messageOf(error); const { words } = splitErrorCode(text); return words.trim() === '' ? text : words; };

export interface JobGoalTagProps {
  readonly client: HostClient | undefined;
  /** The command job's job_id or the Jobs run's run_id; the host tells which. */
  readonly jobId: string;
  readonly running: boolean;
}

/** The operator's "Add to goal." for one running job or Jobs run. It lists the
 * active goals, then asks the host for the same tag the agent's goal_tag tool
 * performs. The host is the authority: tagging a job that is already part of the
 * goal is answered "Already part of goal", so nothing is held or reserved here.
 * The button is disabled with its reason when the job has ended or no goal is
 * active; the host's receipt or refusal shows beside it and is logged. */
export function JobGoalTag({ client, jobId, running }: JobGoalTagProps): ReactElement {
  const [choices, setChoices] = useState<readonly JobGoalChoice[] | null>(null);
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<{ readonly text: string; readonly failed: boolean } | null>(null);
  const scopeRef = useRef({ client, jobId }); scopeRef.current = { client, jobId };
  const inFlight = useRef<symbol | null>(null);
  const load = useCallback(async (): Promise<void> => {
    if (client === undefined) return;
    const scope = scopeRef.current;
    const current = () => scopeRef.current.client === scope.client && scopeRef.current.jobId === scope.jobId;
    try { const goals = (await client.jobsGoalChoices()).goals; if (current()) setChoices(goals); } catch (cause: unknown) {
      void client.uiEvent({ level: 'warn', event: 'jobs.goal_choices_failed', surface: 'jobs', cause: messageOf(cause).slice(0, 200), fields: { job_id: scope.jobId } }).catch(() => undefined);
      if (current()) { setChoices(null); setResult({ text: `Active goals could not be read. ${shownOf(cause)}`, failed: true }); }
    }
  }, [client]);
  useEffect(() => { inFlight.current = null; setBusy(false); setOpen(false); setResult(null); setChoices(null); void load(); }, [jobId, load]);

  const readFailed = choices === null && result !== null && result.failed;
  const reason = client === undefined ? 'The native host is unavailable.'
    : !running ? 'This job has ended; only a running job can be added to a goal.'
    : readFailed ? null
    : choices === null ? 'Reading active goals.'
    : choices.length === 0 ? 'No goal is active. Create or resume a goal first.' : null;

  const tag = async (goal: JobGoalChoice): Promise<void> => {
    if (client === undefined || busy) return;
    const token = Symbol('goal-tag'); inFlight.current = token;
    const sameScope = () => scopeRef.current.client === client && scopeRef.current.jobId === jobId;
    setBusy(true); setOpen(false); setResult({ text: `Adding the job to "${goalLabel(goal)}".`, failed: false });
    try {
      const receipt = await client.jobsGoalTag({ job_id: jobId, goal_id: goal.goal_id, standing_agent_id: goal.standing_agent_id });
      if (sameScope()) setResult({ text: `${receipt.outcome === 'tagged' ? 'Added to goal' : 'Already part of goal'} "${goalLabel(goal)}". ${sentence(receipt.effect)}.`, failed: false });
    } catch (cause: unknown) {
      void client.uiEvent({ level: 'warn', event: 'jobs.goal_tag_failed', surface: 'jobs', cause: messageOf(cause).slice(0, 200), fields: { job_id: jobId, goal_id: goal.goal_id } }).catch(() => undefined);
      if (sameScope()) setResult({ text: shownOf(cause), failed: true });
    } finally { if (inFlight.current === token) { inFlight.current = null; if (sameScope()) { setBusy(false); void load(); } } }
  };

  return <div className="jobs__goal-tag">
    <button type="button" className="jobs__goal-tag-button" disabled={reason !== null || busy} aria-expanded={open} title={reason ?? (readFailed ? 'Read the active goals again' : 'Make the goal wait for this job and continue on its result')} onClick={() => { if (readFailed) { setResult(null); void load(); } else setOpen((value) => !value); }}>Add to goal.</button>
    {result !== null ? <span className={result.failed ? 'jobs__goal-tag-error' : 'jobs__muted'} role={result.failed ? 'alert' : 'status'}>{result.text}</span> : null}
    {open && reason === null && !busy && choices !== null ? <ul className="jobs__goal-tag-list" aria-label="Active goals">{choices.map((goal) => <li key={goal.goal_id}><button type="button" className="jobs__goal-tag-choice" onClick={() => void tag(goal)}>{goalLabel(goal)}</button></li>)}</ul> : null}
  </div>;
}
