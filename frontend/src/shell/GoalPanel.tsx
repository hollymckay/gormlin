import { CodedMessage } from './CodedMessage';
import { useEffect, useState } from 'react';
import { createPushedReadController } from '../bridge/stateTopic';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import type { GoalView } from '../bridge/generated/goals.gen';
import { GoalRuns } from '../goals/GoalRuns';
import { GoalSteps } from '../goals/GoalSteps';
import { OtherChatGoals } from '../goals/OtherChatGoals';
import { currentStep, goalStateText, stepSummary, stepsOf } from '../goals/goalSummary';
import type { HostClient } from '../bridge/client';
import type { ConversationCatalogEntry, ConversationCoordinate } from '../bridge/generated/conversation.gen';
import type { ActiveGoal } from './useActiveGoal';
import './PlanCard.css';

export function ChatGoals({ active, onOpenRun, client, coordinate, catalog }: {
  readonly active: ActiveGoal;
  readonly onOpenRun: (runId: string) => void;
  readonly client: HostClient;
  readonly coordinate: ConversationCoordinate | null;
  readonly catalog: readonly ConversationCatalogEntry[];
}) {
  return <>
    <EndedGoalFailure active={active} />
    <GoalPanel key={active.goal?.goal_id} active={active} client={client} onOpenRun={onOpenRun} />
    {coordinate && <OtherChatGoals key={coordinate.conversation_id} client={client}
      conversationId={coordinate.conversation_id} standingAgentId={coordinate.standing_agent_id}
      catalog={catalog} onMoved={active.refresh} />}
  </>;
}

/** What went wrong with a control on a goal that has since left the chat, named so it is not read as the next goal's. */
export function EndedGoalFailure({ active }: { readonly active: ActiveGoal }) {
  const failed = active.endedFailure;
  if (!failed) return null;
  return <section className="goalPanel" aria-label="Earlier goal">
    <div className="goalPanel__body">
      <p className="planCard__error" role="alert">Goal &ldquo;{failed.objective}&rdquo;: <CodedMessage text={failed.error} /></p>
      <div className="goalPanel__actions"><button type="button" className="target-size" onClick={active.dismissEndedFailure}>Dismiss</button></div>
    </div>
  </section>;
}

/**
 * The goal line above the composer: one line saying what the goal is and where it stands, so the
 * conversation keeps its room. Opening it shows the step checklist, the goal's Jobs and the
 * pause/resume/stop controls. Renders nothing without a goal.
 */
export function GoalPanel({ active, client, onOpenRun }: { readonly active: ActiveGoal; readonly client: HostClient; readonly onOpenRun: (runId: string) => void }) {
  const [open, setOpen] = useState(false);
  const { goal } = active;
  if (!goal) return null;
  const steps = stepsOf(goal);
  const summary = [stepSummary(goal), goalStateText(goal)].filter(Boolean).join(' · ');
  const now = currentStep(goal);
  return <section className="goalPanel" aria-label={`Goal, ${summary}`} data-state={goal.state}>
    <button type="button" className="goalPanel__toggle target-size" aria-expanded={open} onClick={() => setOpen(!open)}>
      <span className="goalPanel__title"><span aria-hidden="true">{open ? '▾' : '▸'} </span>Goal: {goal.spec.objective}</span><span className="goalPanel__summary">{summary}</span>
    </button>
    {open && <div className="goalPanel__body" role="region" aria-label="Goal details" tabIndex={0}>
      {now && goal.state === 'active' ? <p className="goalPanel__now">Now: {now.text}</p> : null}
      {steps.length > 0 ? <GoalSteps steps={steps} label="Goal steps" /> : null}
      <ExpandedJobs client={client} goal={goal} onOpenRun={onOpenRun} />
      {active.error ? <p className="planCard__error" role="alert"><CodedMessage text={active.error} /></p> : null}
      <div className="goalPanel__actions">
        {goal.state === 'active' && <button type="button" className="target-size" disabled={active.busy} title="Pauses the goal; running work finishes, and the goal starts nothing new" onClick={() => active.control('pause')}>Pause</button>}
        {['paused', 'blocked', 'budget_exhausted'].includes(goal.state) && <button type="button" className="target-size" disabled={active.busy} onClick={() => active.control('resume')}>Resume</button>}
        <button type="button" className="target-size" disabled={active.busy} title="Stops the goal and cancels its running work" onClick={() => active.control('stop')}>Stop goal</button>
      </div>
    </div>}
  </section>;
}

// Only the expanded panel asks for Jobs. Its subscription is scoped to the
// exact goal, independently of transcript revisions and the closed indicators.
function ExpandedJobs({ client, goal, onOpenRun }: {
  readonly client: HostClient; readonly goal: GoalView; readonly onOpenRun: (id: string) => void;
}) {
  const { goal_id: goalId, target: { current: { conversation_id, standing_agent_id } } } = goal;
  const [jobs, setJobs] = useState<Pick<GoalView, 'runs' | 'runs_more'> | null>(null);
  const [error, setError] = useState('');
  useEffect(() => createPushedReadController(client, ['jobs', 'global_work'], async (guard) => {
    try {
      const reply = await client.readGoals({ conversation_id, standing_agent_id },
        { goalId, thisConversation: true, projection: 'current', allPages: false });
      guard.check();
      const row = reply.goals[0];
      if (row?.goal_id !== goalId) throw new Error('The goal is no longer in this chat.');
      setJobs({ runs: row.runs, runs_more: row.runs_more });
      setError('');
    } catch (cause) {
      if (guard.isCurrent()) setError(bridgeFailureText(cause) || 'Jobs could not be read.');
      throw cause;
    }
  }, { minGapMs: 1000 }).dispose, [client, conversation_id, standing_agent_id, goalId]);
  if (error) return <p role="alert" className="planCard__error"><CodedMessage text={error} /></p>;
  if (!jobs) return <p role="status">Reading jobs...</p>;
  return <GoalRuns runs={jobs.runs ?? []} runsMore={jobs.runs_more === true} onOpenRun={onOpenRun} />;
}
