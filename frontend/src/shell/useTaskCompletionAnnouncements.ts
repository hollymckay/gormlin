import { useEffect } from 'react';
import type { HostClient } from '../bridge/client';
import type { DAGRunSummary, DAGSnapshot, DAGTaskSnapshot } from '../bridge/generated/dag.gen';
import { subscribePushedRead } from '../bridge/stateTopic';
import { bridgeFailureText } from '../bridge/bridgeFailureText';
import { reportActiveUIEvent } from '../diagnostic/uiEvent';
import { useAnnouncer } from './useAnnouncer';
import { taskCompletedAt, taskCompletionText, taskCountText } from './taskCompletionText';

/** What the last read of the run page showed for one run. */
interface RunSeen {
  readonly completed: number;
  /** The run's completed task ids, once its tasks have been read. */
  readonly tasks?: ReadonlySet<string>;
}

const PAGE = { session_only: true, limit: 32, hold_limit: 1 } as const;

function report(decision: string, fields: Record<string, string | number | boolean>): void {
  reportActiveUIEvent({ level: 'debug', event: 'shell.announce.task_completed', surface: 'shell', fields: { decision, ...fields } });
}

/** The run's tasks that completed since the last read, and how they were told apart. */
function freshTasks(tasks: readonly DAGTaskSnapshot[], before: RunSeen | undefined, rise: number) {
  const completed = tasks.filter((task) => task.state === 'completed');
  if (before?.tasks !== undefined) {
    const known = before.tasks;
    return { completed, fresh: completed.filter((task) => !known.has(task.task_id)), matchedBy: 'known_tasks' };
  }
  // First read of this run's tasks: the newest completions, as many as the count rose.
  const newest = [...completed].sort((a, b) => taskCompletedAt(b).localeCompare(taskCompletedAt(a)));
  return { completed, fresh: newest.slice(0, rise), matchedBy: 'completion_time' };
}

/**
 * A completed task is announced politely, once, by its title. The host pushes 'dag' when a run
 * changes; each push reads the run page and compares each run's completed count with the last read.
 * The first read is the baseline and announces nothing, so a page that already holds completed
 * tasks stays silent. A run whose count rose has its tasks read to name the new completions.
 */
export function useTaskCompletionAnnouncements(client: HostClient, enabled: boolean): void {
  const { announce } = useAnnouncer();
  useEffect(() => {
    if (!enabled || typeof window === 'undefined') return undefined;
    let alive = true;
    let seen: Map<string, RunSeen> | null = null;
    let oldestSequence = 0;

    /** The line for one run whose completed count rose, or '' when none of its tasks is new. */
    const runLine = async (run: DAGRunSummary, before: RunSeen | undefined, rise: number): Promise<string> => {
      let tasks: readonly DAGTaskSnapshot[];
      try {
        const detail = await client.queryDAG({ session_only: true, limit: 1, hold_limit: 1, run_id: run.run_id });
        tasks = detail.run?.tasks ?? [];
      } catch (cause) {
        report('announced', { run_id: run.run_id, count: rise, matched_by: 'count_only',
          cause: bridgeFailureText(cause) });
        return taskCountText(rise, run.title);
      }
      const { completed, fresh, matchedBy } = freshTasks(tasks, before, rise);
      const entry = seen?.get(run.run_id);
      if (seen !== null && entry !== undefined) seen.set(run.run_id, { ...entry, tasks: new Set(completed.map((task) => task.task_id)) });
      if (fresh.length === 0) { report('skipped', { run_id: run.run_id, count: rise, cause: 'no_new_completed_task', matched_by: matchedBy }); return ''; }
      report('announced', { run_id: run.run_id, count: fresh.length, matched_by: matchedBy });
      return taskCompletionText(fresh, run.title);
    };

    const read = async (): Promise<void> => {
      let page: DAGSnapshot;
      try { page = await client.queryDAG(PAGE); } catch (cause) {
        report('skipped', { cause: 'run_page_unread', error: bridgeFailureText(cause) });
        return;
      }
      if (!alive) return;
      const previous = seen;
      const next = new Map<string, RunSeen>();
      const rising: { run: DAGRunSummary; before: RunSeen | undefined; rise: number }[] = [];
      for (const run of page.runs) {
        const completed = run.progress?.completed ?? 0;
        const before = previous?.get(run.run_id);
        next.set(run.run_id, { completed, tasks: before?.tasks });
        // A run older than the last page entered it only because a newer one left; it is a baseline too.
        const newRun = before === undefined && run.sequence > oldestSequence;
        const rise = completed - (before?.completed ?? 0);
        if (previous !== null && rise > 0 && (before !== undefined || newRun)) rising.push({ run, before, rise });
      }
      seen = next;
      oldestSequence = page.runs.reduce((low, run) => Math.min(low, run.sequence), page.runs[0]?.sequence ?? oldestSequence);
      if (previous === null) { report('baseline', { runs: page.runs.length }); return; }
      // One announcement per read: a second write to the region before the first is read would replace it.
      const lines: string[] = [];
      for (const item of rising) {
        const line = await runLine(item.run, item.before, item.rise);
        if (!alive) return;
        if (line !== '') lines.push(line);
      }
      if (lines.length > 0) announce('polite', lines.join(' '));
    };

    const stop = subscribePushedRead(client, 'dag', read, { minGapMs: 1000 });
    return () => { alive = false; stop(); };
  }, [announce, client, enabled]);
}
