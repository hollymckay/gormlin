import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { bridgeFailureText } from './bridgeFailureText';
import { SchemaGoalsApply, SchemaGoalsRead } from './generated/goals.gen';
import type { GoalCommand, GoalCommandOutcome, GoalReadProjection, GoalReadReply, GoalSpec, GoalView } from './generated/goals.gen';

type Request = (kind: string, schema: string, payload: Record<string, unknown>, replies: readonly string[], deadlineMs?: number) => Promise<unknown>;

/** The command the page sends. The host sets spec.target itself, so the page does not. */
export type GoalCommandDraft = Omit<GoalCommand, 'spec'> & { readonly spec?: Omit<GoalSpec, 'target'> };
/** allPages follows every cursor (the default); thisConversation limits the list to the current chat.
 * excludeCompleted still includes stopped goals; unfinishedOnly skips both. 'current' skips history; 'summary' also skips Jobs. */
export interface GoalReadOptions {
  readonly goalId?: string;
  readonly allPages?: boolean;
  readonly thisConversation?: boolean;
  readonly excludeCompleted?: boolean;
  readonly unfinishedOnly?: boolean;
  readonly projection?: GoalReadProjection;
}
export interface GoalScope { readonly conversation_id: string; readonly standing_agent_id: string }

export interface GoalsClient {
  readGoals(scope: GoalScope, options?: GoalReadOptions): Promise<GoalReadReply>;
  applyGoal(scope: GoalScope, command: GoalCommandDraft): Promise<GoalCommandOutcome>;
}

// Replies come from Gormlin's own host and are typed by the generated wire layer
// (go run ./tools/wiregen), so they are not re-validated here.
export function goalsRequests(request: Request): GoalsClient {
  return {
    async readGoals(scope, options = {}) {
      if ('goalId' in options && !options.goalId) throw new Error('An exact goal read requires a goal ID.');
      const goals: GoalView[] = [];
      const cursors = new Set<string>();
      let cursor: string | undefined;
      let last: GoalReadReply | undefined;
      do {
        const result = (await request('query', SchemaGoalsRead, { ...scope, ...(options.goalId ? { goal_id: options.goalId, limit: 1 } : { limit: 50 }),
          ...(cursor ? { cursor } : {}),
          ...(options.thisConversation ? { this_conversation: true } : {}), ...(options.excludeCompleted ? { exclude_completed: true } : {}),
          ...(options.unfinishedOnly ? { unfinished_only: true } : {}),
          ...(options.projection ? { projection: options.projection } : {}) }, [SchemaGoalsRead], 30_000)) as GoalReadReply;
        last = result;
        goals.push(...result.goals);
        cursor = result.next_cursor;
        if (options.allPages === false) return { ...result, goals };
        if (cursor && cursors.has(cursor)) throw new Error('Goal history returned a repeating cursor; refresh and try again.');
        if (cursor) cursors.add(cursor);
      } while (cursor);
      const { next_cursor: _end, ...settled } = last as GoalReadReply;
      return { ...settled, goals };
    },
    async applyGoal(scope, command) {
      try {
        return (await request('command', SchemaGoalsApply, { ...scope, command }, [SchemaGoalsApply], 30_000)) as GoalCommandOutcome;
      } catch (failure) {
        // A command that never reached the host leaves no host line, so the page names the refusal itself: which stage, what the host or transport said.
        const row = (typeof failure === 'object' && failure !== null ? failure : {}) as { readonly code?: unknown; readonly delivery?: unknown };
        const stage = row.delivery === 'unsent' ? 'page_to_host' : row.delivery === 'uncertain' ? 'host_reply' : 'host_refused';
        reportActiveUIEvent({ level: 'warn', event: 'goals.command.failed', surface: 'shell', conversation_id: scope.conversation_id, cause: bridgeFailureText(failure),
          fields: { action: command.action, goal_id: command.goal_id ?? '', goal_revision: command.goal_revision ?? 0, command_id: command.command_id, stage,
            code: typeof row.code === 'string' ? row.code : 'unclassified', delivery: typeof row.delivery === 'string' ? row.delivery : 'replied' } });
        throw failure;
      }
    },
  };
}
