// goal-count-closed: the closed Goals button keeps its count of current goals from the unfinished 'summary' read, never the
// detail of every goal. The goal is paused, resumed and stopped from the in-chat goal line while the Goals panel is
// closed, and the button's label is read after each press. The host's goal read lines (`goals` in
// --debug) since the panel closed are counted by projection: only unfinished summaries may be listed.
import { execFileSync } from 'node:child_process';
import { sleep, mono, openGoals } from './lib.mjs';
import { requireAll } from './scenarios.mjs';

const alive = (secs) => { try { return execFileSync('pgrep', ['-fx', `sleep ${secs}`]).toString().trim().split('\n').length; } catch { return 0; } };
const reap = (secs) => { try { execFileSync('pkill', ['-fx', `sleep ${secs}`]); } catch { /* none left */ } };

async function until(fn, ms) {
  const end = mono() + ms;
  while (mono() < end) { const got = await fn(); if (got) return got; await sleep(150); }
  return null;
}

export async function goalCountClosed(ctx) {
  const { page, log } = ctx;
  const label = () => page.locator('button.goals__trigger').first().getAttribute('aria-label');
  await openGoals(page);
  await page.getByRole('button', { name: 'New goal' }).click();
  await page.getByLabel('Objective').fill('witness count WITNESS_GOAL 103');
  await page.getByLabel('Completion criteria').fill('the sleep ends');
  await page.getByRole('button', { name: 'Create goal' }).click();
  await until(() => alive(103) > 0, 15000);
  await page.getByRole('button', { name: 'Close goals' }).click();
  const closed = log.mark();
  const result = { created: await until(async () => (await label()) === 'Goals, 1 current' && 'Goals, 1 current', 8000) ?? `label=${await label()}` };
  await page.locator('button.goalPanel__toggle').first().click(); // the in-chat goal line, not the Goals panel
  const press = async (word, next) => {
    const at = mono();
    await page.locator('.goalPanel__actions button', { hasText: new RegExp(`^${word}$`) }).first().click();
    const shown = await until(() => page.locator('.goalPanel__actions button', { hasText: new RegExp(`^${next}$`) }).first().isVisible(), 15000);
    await sleep(1500); // a jobs push and the trigger's count read follow the press
    return `${shown ? `${next} shown ${Math.round(mono() - at)} ms after` : `${next} NOT shown in 15 s`}; label=${await label()}`;
  };
  result.pause = await press('Pause', 'Resume');
  result.resume = await press('Resume', 'Pause');
  const stopAt = mono();
  await page.locator('.goalPanel__actions button', { hasText: /^Stop goal$/ }).first().click();
  const dropped = await until(async () => (await label()) === 'Goals', 15000);
  result.stop = dropped ? `label=Goals ${Math.round(mono() - stopAt)} ms after Stop goal` : `label still ${await label()} 15 s after Stop goal`;
  // A list read names no goal; the expanded chat card and its actions can read one goal by id.
  const reads = log.after(closed).filter((r) => r.module === 'goals' && /^goal (projected read observed|read slow)$/.test(r.msg || ''));
  const lists = reads.filter((r) => !r.goal_id);
  const by = (p) => lists.filter((r) => r.projection === p).length;
  result.closed_panel_list_reads = reads.length ? `summary=${by('summary')} current=${by('current')} detail=${by('detail')} (reads of one goal by id: ${reads.length - lists.length})`
    : 'none logged (they need `goals` in --debug)';
  await ctx.shot('goal-count-closed');
  reap(103);
  console.log('\n--- goal-count-closed ---');
  for (const [k, v] of Object.entries(result)) console.log(`goal-count-closed: ${k}=${v}`);
  ctx.results.push({ name: 'goal-count-closed', ...result });
  const counts = 'label=Goals, 1 current';
  requireAll('goal-count-closed', {
    'the count follows Create goal': result.created === 'Goals, 1 current',
    'the count follows Pause': result.pause.startsWith('Resume shown') && result.pause.endsWith(counts),
    'the count follows Resume': result.resume.startsWith('Pause shown') && result.resume.endsWith(counts),
    'the count follows Stop goal': dropped,
    'the closed panel lists only unfinished summaries, never Jobs or detail': lists.length > 0 &&
      lists.every((r) => r.projection === 'summary' && r.unfinished_only === true && r.history_omitted === true),
  });
}
