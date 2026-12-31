import { useEffect, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import type { ConversationCatalogEntry } from '../bridge/generated/conversation.gen';
import type { GoalView } from '../bridge/generated/goals.gen';
import { createPushedReadController, type PushedReadController } from '../bridge/stateTopic';
import { createPersistentFailureProbe } from '../diagnostic/persistentFailure';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { goalIsLive, goalSourceChat, goalStateWord } from './goalSummary';
import './OtherChatGoals.css';

interface Props {
  readonly client: HostClient;
  readonly conversationId: string;
  readonly standingAgentId: string;
  readonly catalog: readonly ConversationCatalogEntry[];
  readonly onMoved: () => void;
}

/** Mounted per conversation so a late reply cannot update the next chat. */
export function OtherChatGoals({ client, conversationId, standingAgentId, catalog, onMoved }: Props) {
  const [goals, setGoals] = useState<readonly GoalView[]>([]);
  const [moving, setMoving] = useState<string | null>(null);
  const [error, setError] = useState('');
  const reader = useRef<PushedReadController | null>(null);
  useEffect(() => {
    const probe = createPersistentFailureProbe({ event: 'goals.read.failed', surface: 'chat',
      report: reportActiveUIEvent, conversation_id: conversationId, fields: { read: 'unfinished goals in other chats' } });
    const controller = createPushedReadController(client, ['jobs', 'global_work'], async (guard) => {
      try {
        const result = await client.readGoals({ conversation_id: conversationId, standing_agent_id: standingAgentId },
          { unfinishedOnly: true, projection: 'summary' });
        guard.check();
        setGoals(result.goals.filter((goal) => goalIsLive(goal) && goal.target.current.conversation_id !== conversationId));
        probe.ok();
      } catch (reason) {
        if (guard.isCurrent()) probe.fail(bridgeFailureText(reason));
        throw reason;
      }
    }, { minGapMs: 1000 });
    reader.current = controller;
    return () => { reader.current = null; controller.dispose(); };
  }, [client, conversationId, standingAgentId]);

  const move = async (goal: GoalView) => {
    const current = reader.current;
    if (!current || moving) return;
    setMoving(goal.goal_id);
    setError('');
    try {
      const outcome = await client.applyGoal({ conversation_id: conversationId, standing_agent_id: standingAgentId },
        { schema_version: 'gormlin.goals.apply.v1', command_id: globalThis.crypto.randomUUID(), action: 'move',
          goal_id: goal.goal_id, move_to_conversation_id: conversationId });
      if (reader.current !== current) return;
      current.invalidate();
      setGoals((previous) => previous.filter((row) => row.goal_id !== goal.goal_id));
      onMoved();
      if (outcome.follow_up_failure) setError(`Goal moved. ${outcome.follow_up_failure.cause}`);
    } catch (reason) {
      if (reader.current !== current) return;
      const message = (reason as { readonly message?: unknown } | null)?.message;
      setError(typeof message === 'string' && message ? message : 'The goal could not be moved. Try again.');
    } finally {
      if (reader.current === current) {
        setMoving(null);
        void current.refresh().catch(() => undefined);
      }
    }
  };

  if (!goals.length && !error) return null;
  return <section className="otherChatGoals" aria-label="Unfinished goals in other chats">
    {goals.map((goal) => <div className="otherChatGoals__row" key={goal.goal_id}>
      <div className="otherChatGoals__detail">
        <strong>{goal.spec.objective}</strong>
        <span>{goalStateWord(goal)} · {goalSourceChat(goal, catalog)}</span>
      </div>
      <button type="button" className="goals__button goals__button--primary target-size" disabled={moving !== null}
        aria-label={`Move to this chat: ${goal.spec.objective}`} onClick={() => { void move(goal); }}>
        {moving === goal.goal_id ? 'Moving…' : 'Move to this chat'}
      </button>
    </div>)}
    {error && <p className="planCard__error" role="alert">{error}</p>}
  </section>;
}
