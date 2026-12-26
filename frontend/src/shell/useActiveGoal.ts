import { createPushedReadController } from '../bridge/stateTopic';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { HostClient } from '../bridge/client';
import type { ConversationCoordinate } from '../bridge/generated/conversation.gen';
import type { GoalAction, GoalView } from '../bridge/generated/goals.gen';
import { goalIsLive, goalTargets } from '../goals/goalSummary';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { sameGoalProjection } from './goalProjection';

export interface ActiveGoal {
  /** The conversation's newest goal that is not completed or stopped, or null when it has none. */
  readonly goal: GoalView | null;
  readonly busy: boolean;
  readonly error: string | null;
  /** A failure of the last control on a goal that is no longer shown (Stop takes its goal away). */
  readonly endedFailure: { readonly objective: string; readonly error: string } | null;
  readonly dismissEndedFailure: () => void;
  readonly refresh: () => void;
  readonly control: (action: Extract<GoalAction, 'pause' | 'resume' | 'stop'>) => void;
}

/**
 * The conversation's active goal, read from the goal owner (goals persist in
 * the host, so a restart shows the same goal and step states). A failed
 * background read keeps the last observed goal; "no goal" is not an error and
 * renders nothing.
 */
export function useActiveGoal(client: HostClient, ready: boolean, coordinate: ConversationCoordinate | null, revision: string): ActiveGoal {
  const conversationId = coordinate?.conversation_id;
  const standingAgentId = coordinate?.standing_agent_id;
  const [loaded, setLoaded] = useState<{ readonly id: string | undefined; readonly goal: GoalView | null }>({ id: conversationId, goal: null });
  const [busyGoal, setBusyGoal] = useState<string | null>(null);
  const [failure, setFailure] = useState<{ goalId: string; objective: string; error: string } | null>(null);
  const loadedRef = useRef(loaded);
  loadedRef.current = loaded;
  const epoch = useRef(0);
  const refresh = useCallback(async () => {
    if (!ready || !conversationId || !standingAgentId) return;
    const mine = epoch.current;
    try {
      const reply = await client.readGoals({ conversation_id: conversationId, standing_agent_id: standingAgentId },
        { allPages: true, thisConversation: true, unfinishedOnly: true, projection: 'current' });
      const mineNow = reply.goals.filter((goal) => goalIsLive(goal) && goalTargets(goal, conversationId));
      mineNow.sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
      if (epoch.current === mine) {
        const next = mineNow[0] ?? null;
        const previous = loadedRef.current;
        if (previous.id === conversationId && sameGoalProjection(previous.goal, next)) {
          reportActiveUIEvent({ level: 'debug', event: 'goal.read.reply_unchanged', surface: 'chat', conversation_id: conversationId, cause: 'same_goal_projection' });
        } else {
          const updated = { id: conversationId, goal: next };
          loadedRef.current = updated;
          setLoaded(updated);
        }
      }
    } catch {
      // A failed background read keeps the last observed goal; the bridge already logged the cause.
    }
  }, [client, ready, conversationId, standingAgentId]);
  useEffect(() => { epoch.current += 1; setBusyGoal(null); setFailure(null); }, [conversationId]);
  useEffect(() => { void refresh(); }, [refresh, revision]);
  useEffect(() => {
    if (!ready || !conversationId) return undefined;
    // A goal is a job file plus the work it drives: read it again when either moves.
    return createPushedReadController(client, ['jobs', 'global_work'], refresh, { minGapMs: 1000, initialRead: false }).dispose;
  }, [client, ready, conversationId, refresh]);

  const goal = loaded.id === conversationId ? loaded.goal : null;
  const control = useCallback((action: Extract<GoalAction, 'pause' | 'resume' | 'stop'>) => {
    if (!goal || !conversationId || !standingAgentId) return;
    const goalId = goal.goal_id;
    const objective = goal.spec.objective;
    const mine = epoch.current;
    setBusyGoal(goalId);
    setFailure((prev) => prev?.goalId === goalId ? null : prev); // another goal's failure stays until it is dismissed
    const finish = (error: string | null) => {
      if (mine !== epoch.current) return;
      setBusyGoal((prev) => prev === goalId ? null : prev);
      if (error) setFailure({ goalId, objective, error });
    };
    void client.applyGoal({ conversation_id: conversationId, standing_agent_id: standingAgentId },
      { schema_version: 'gormlin.goals.apply.v1', command_id: globalThis.crypto.randomUUID(), action, goal_id: goal.goal_id })
      .then(async (outcome) => {
        if (mine !== epoch.current) return;
        await refresh();
        finish(outcome.follow_up_failure ? `${outcome.follow_up_failure.cause} The goal change itself was saved.` : null);
      })
      .catch((cause: unknown) => finish(bridgeFailureText(cause) || 'The goal change could not be saved.'));
  }, [client, goal, conversationId, standingAgentId, refresh]);
  const busy = goal !== null && busyGoal === goal.goal_id;
  const ofThisGoal = goal !== null && failure?.goalId === goal.goal_id;
  const error = ofThisGoal ? failure.error : null;
  const endedFailure = ofThisGoal ? null : failure;
  return useMemo(() => ({ goal, busy, error, endedFailure, dismissEndedFailure: () => setFailure(null), refresh: () => { void refresh(); }, control }),
    [goal, busy, error, endedFailure, refresh, control]);
}
