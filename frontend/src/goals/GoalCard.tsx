import type { GoalAction, GoalView } from '../bridge/generated/goals.gen';
import type { GoalsClient, GoalScope } from '../bridge/goalsClient';
import { GoalAccountingPanel } from './GoalAccountingPanel';
import { GoalRuns } from './GoalRuns';
import { budgetSummary } from './goalBudgetText';
import { goalIsLive, goalStateWord } from './goalSummary';
import { resumeHint, resumeLabel } from './goalResumeText';

interface Props {
  readonly client: GoalsClient;
  readonly scope: GoalScope;
  readonly goal: GoalView;
  readonly busy: boolean;
  readonly accountingReady: boolean;
  readonly onEdit: (goal: GoalView) => void;
  readonly onReopen: (goal: GoalView) => void;
  readonly onEfficiency: (goal: GoalView) => void;
  readonly onAction: (goal: GoalView, action: Extract<GoalAction, 'pause' | 'resume' | 'stop'>) => void;
  /** Set for a goal that lives in another chat: attaches it to the open one. */
  readonly onMoveHere?: (goal: GoalView) => void;
  readonly sourceChat?: string;
}

/** Who set the goal, in plain words; null when no create receipt was kept. */
function setByText(goal: GoalView): string | null {
  const by = goal.created_by;
  if (!by) return null;
  if (by.actor === 'operator') return 'Set by you';
  const agent = by.standing_agent_id ? ` (${by.standing_agent_id})` : '';
  return by.set_by_agent_tool ? `Set by the agent${agent}` : `Set by the agent${agent} at your request`;
}

export function GoalCard({ client, scope, goal, busy, accountingReady, onEdit, onReopen, onEfficiency, onAction, onMoveHere, sourceChat }: Props) {
  const latestProgress = goal.progress.length ? goal.progress[goal.progress.length - 1] : undefined;
  const completion = [...goal.receipts].reverse().find((receipt) => receipt.completion)?.completion;
  const finished = !goalIsLive(goal);
  const stateWord = goalStateWord(goal);
  const setBy = setByText(goal);
  return <article className={finished ? 'goals__item goals__item--finished' : 'goals__item'}>
    <h3>{goal.spec.objective}</h3>
    <p className="goals__state">{finished ? `${stateWord.charAt(0).toUpperCase()}${stateWord.slice(1)} (finished)` : stateWord}</p>
    {setBy && <p className="goals__setby">{setBy}</p>}
    {latestProgress && <p>Progress: {latestProgress.summary}</p>}
    {completion && <p className="goals__completion">Completion: {completion.summary}</p>}
    <p>Budget: {budgetSummary(goal)}</p>
    <GoalRuns runs={goal.runs ?? []} runsMore={goal.runs_more === true} />
    {sourceChat && <p className="goals__setby">{sourceChat}</p>}
    {goal.state === 'blocked' && goal.blocker?.cause && <p className="goals__cause">{goal.blocker.cause}</p>}
    {goal.state === 'blocked' && goal.blocker?.needs && <p className="goals__cause">Needs from you: {goal.blocker.needs}</p>}
    <GoalAccountingPanel ready={accountingReady} client={client} scope={scope} goal={goal} />
    {/* Pause, Resume and Stop are never disabled by another change in flight: the operator's control acts at once. */}
    <div className="goals__actions">
      {goal.state === 'completed'
        ? <><button type="button" className="goals__button goals__button--primary" onClick={() => onReopen(goal)} disabled={busy}>Reopen as new goal</button>
          <button type="button" className="goals__button" onClick={() => onEfficiency(goal)} disabled={busy}>Efficiency comparison</button></>
        : <button type="button" className="goals__button" onClick={() => onEdit(goal)} disabled={busy}>Edit</button>}
      {onMoveHere && <button type="button" className="goals__button goals__button--primary" onClick={() => onMoveHere(goal)} disabled={busy}
        title="Attaches the goal to this chat; an active goal continues here">Move to this chat</button>}
      {goal.state === 'active' && <button type="button" className="goals__button" onClick={() => onAction(goal, 'pause')} title="Pauses the goal; running work finishes, nothing new starts">Pause</button>}
      {['paused', 'blocked', 'budget_exhausted'].includes(goal.state) && <button type="button" className="goals__button" onClick={() => onAction(goal, 'resume')} title={resumeHint(goal)} aria-label={resumeLabel(goal)}>Resume</button>}
      {!['stopped', 'completed'].includes(goal.state) && <button type="button" className="goals__button goals__stop" onClick={() => onAction(goal, 'stop')}
        title="Stops the goal and cancels its running work" aria-label={`Stop ${goal.spec.objective}; stops the goal and cancels its running work`}>Stop goal</button>}
    </div>
  </article>;
}
