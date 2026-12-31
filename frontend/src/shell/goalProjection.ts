import type { GoalView } from '../bridge/generated/goals.gen';

function goalPanelProjection(goal: GoalView | null) {
  if (goal === null) return null;
  return {
    id: goal.goal_id,
    state: goal.state,
    objective: goal.spec.objective,
    steps: (goal.spec.steps ?? []).map(({ text, status }) => ({ text, status })),
    blocker: goal.blocker?.cause,
  };
}

export function sameGoalProjection(a: GoalView | null, b: GoalView | null): boolean {
  return a === b || JSON.stringify(goalPanelProjection(a)) === JSON.stringify(goalPanelProjection(b));
}
